// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package netstack ends connections of an adapter here and opens each again by a Dialer. A
// gVisor userspace TCP/IP stack terminates the flows that a router hands it
// (via Inject), dials the real destination, and splices bytes both ways.
//
// What goes direct is dialed on a socket pinned to the physical NIC, bypassing
// the TUN (IP_UNICAST_IF on Windows, SO_BINDTODEVICE/SO_MARK on Linux): raw
// TCP cannot be sent on Windows. What goes through the tunnel is dialed as a
// stream, where the exit takes those.
package netstack

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/ferry"
	"github.com/AFK-in-RL/tsubasa/memory"

	"github.com/sagernet/gvisor/pkg/buffer"
	"github.com/sagernet/gvisor/pkg/tcpip"
	"github.com/sagernet/gvisor/pkg/tcpip/header"
	"github.com/sagernet/gvisor/pkg/tcpip/network/ipv4"
	"github.com/sagernet/gvisor/pkg/tcpip/network/ipv6"
	"github.com/sagernet/gvisor/pkg/tcpip/stack"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/tcp"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/udp"
	"github.com/sagernet/gvisor/pkg/waiter"
)

const nicID = 1

const maxMTU = 65535

// udpRelayIdle tears down a spliced UDP flow that has been silent this long. UDP
// never signals EOF, so without this every direct UDP flow (DNS, QUIC) would leak
// its two copy goroutines, gVisor endpoint and bound socket forever. Live flows
// (QUIC keepalives etc.) reset the timer on each packet.
const udpRelayIdle = 60 * time.Second

// Dialer opens the real outbound connection for a terminated direct flow. The
// production dialer pins the socket to the physical NIC so it bypasses the TUN;
// tests inject a fake.
type Dialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

type sourceKey struct{}

// Source is the application's end of the connection a Dialer is asked to open
// one for, from the context it is asked with.
func Source(ctx context.Context) netip.AddrPort {
	src, _ := ctx.Value(sourceKey{}).(netip.AddrPort)
	return src
}

type sentKey struct{}

// Sent is what the program has sent so far on the TCP connection that a Dialer is asked to open one for, once that is more
// than so many bytes; it is still to be sent on. nil: nothing more comes, or ctx is over.
func Sent(ctx context.Context, more int) []byte {
	if sent, ok := ctx.Value(sentKey{}).(func(context.Context, int) []byte); ok {
		return sent(ctx, more)
	}
	return nil
}

// Waiter is a Dialer that has some of what it opens wait first, for longer than opening it may take.
type Waiter interface {
	Wait(ctx context.Context, network, addr string) error
}

// Stats are the engine's counters for the control plane.
type Stats struct {
	TCP      uint64 `json:"tcp"`
	UDP      uint64 `json:"udp"`
	DialFail uint64 `json:"dial_fail"`
}

// Engine is a gVisor netstack that terminates and re-dials direct flows.
type Engine struct {
	stack     *stack.Stack
	ep        *line
	dialer    Dialer
	out       func([]byte) error // write a stack-produced packet to the TUN
	dialTO    time.Duration
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex // serializes relay registration with Close
	relays    sync.WaitGroup
	closeOnce sync.Once

	// The connections to this machine's programs (own.go).
	ownMu  sync.RWMutex
	owns   map[ownKey]*own
	anyOwn atomic.Bool

	cTCP, cUDP, cDialFail atomic.Uint64
}

// New builds the engine. mtu is the TUN MTU; dialer opens NIC-bound outbound
// connections; out writes packets the stack produces (e.g. SYN-ACKs, data to
// the app) back to the TUN. A packet is out's until it returns.
func New(mtu uint32, dialer Dialer, out func([]byte) error) (*Engine, error) {
	if err := validateMTU(mtu); err != nil {
		return nil, err
	}
	if dialer == nil {
		return nil, fmt.Errorf("netstack: outbound dialer is required")
	}
	if out == nil {
		return nil, fmt.Errorf("netstack: packet output is required")
	}
	s := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{
			ipv4.NewProtocol, ipv6.NewProtocol,
		},
		TransportProtocols: []stack.TransportProtocolFactory{
			tcp.NewProtocol, udp.NewProtocol,
		},
	})
	ep := newLine(mtu)
	keep := false
	defer func() {
		if !keep {
			ep.Close()
			s.Close()
		}
	}()
	if err := s.CreateNIC(nicID, ep); err != nil {
		return nil, errf("create NIC", err)
	}
	// Accept packets for any address and route everything to our NIC, so the
	// stack will terminate connections to arbitrary destinations.
	if err := s.SetPromiscuousMode(nicID, true); err != nil {
		return nil, errf("promiscuous", err)
	}
	if err := s.SetSpoofing(nicID, true); err != nil {
		return nil, errf("spoofing", err)
	}
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
		{Destination: header.IPv6EmptySubnet, NIC: nicID},
	})
	// A connection that has ended is kept for what of it is still on its way, a minute
	// unless told, and until then nothing else is answered from the same port: the
	// stack looks for a listener to hand that to, and there is none here. Between a
	// program and a stack on its own machine nothing is on its way.
	waits := tcpip.TCPTimeWaitTimeoutOption(10 * time.Millisecond)
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &waits); err != nil {
		return nil, errf("the wait after a connection", err)
	}

	window, err := modest(s)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{stack: s, ep: ep, dialer: dialer, out: out, dialTO: 10 * time.Second, ctx: ctx, cancel: cancel}

	tcpFwd := tcp.NewForwarder(s, window, 2048, e.onTCP)
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)
	udpFwd := udp.NewForwarder(s, e.onUDP)
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)
	keep = true
	return e, nil
}

// modest has the connections that programs have with s hold little, so that who sends much is under
// backpressure soon, where memory is short, and returns how much each may be sent at first (0: as the
// stack has it). A megabyte from the start
// and four once busy, as they would, is all that there is, for a dozen uploads. Between a program and
// a stack on its own machine less than a millisecond's traffic is on its way.
func modest(s *stack.Stack) (window int, err error) {
	if !memory.Short() {
		return 0, nil
	}
	in := tcpip.TCPReceiveBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: 32 << 10, Max: 64 << 10}
	out := tcpip.TCPSendBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: 16 << 10, Max: 256 << 10}
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &in); err != nil {
		return 0, errf("what a connection takes in", err)
	}
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &out); err != nil {
		return 0, errf("what a connection gives out", err)
	}
	return in.Default, nil
}

// Inject feeds a raw IP packet (read from the TUN) into the stack. Only direct
// flows should be injected.
func (e *Engine) Inject(pkt []byte) {
	if len(pkt) == 0 {
		return
	}
	e.comes(pkt)
	e.inject(pkt)
}

func (e *Engine) inject(pkt []byte) {
	var proto tcpip.NetworkProtocolNumber
	switch pkt[0] >> 4 {
	case 4:
		proto = header.IPv4ProtocolNumber
	case 6:
		proto = header.IPv6ProtocolNumber
	default:
		return
	}
	pkb := stack.NewPacketBuffer(stack.PacketBufferOptions{
		Payload: buffer.MakeWithData(pkt),
	})
	e.ep.InjectInbound(proto, pkb)
	pkb.DecRef()
}

// Has reports whether a program's TCP connection from src to dst ends here, and is not over.
func (e *Engine) Has(src, dst netip.AddrPort) bool {
	proto := ipv4.ProtocolNumber
	if dst.Addr().Is6() {
		proto = ipv6.ProtocolNumber
	}
	return e.stack.FindTransportEndpoint(proto, tcp.ProtocolNumber, stack.TransportEndpointID{
		LocalAddress: tcpip.AddrFromSlice(dst.Addr().AsSlice()), LocalPort: dst.Port(),
		RemoteAddress: tcpip.AddrFromSlice(src.Addr().AsSlice()), RemotePort: src.Port(),
	}, nicID) != nil
}

// Run pumps packets the stack produces out to the TUN until ctx is done. Call
// it in its own goroutine.
func (e *Engine) Run(ctx context.Context) {
	var pkt []byte // one after another is put together here: a new one for each was a third of what a download had made
	e.ep.each(ctx, func(pkb *stack.PacketBuffer) {
		views, skip := pkb.AsViewList()
		pkt = pkt[:0]
		for v := views.Front(); v != nil; v = v.Next() {
			b := v.AsSlice()
			n := min(skip, len(b))
			skip -= n
			pkt = append(pkt, b[n:]...)
		}
		if e.goes(pkt) {
			_ = e.out(pkt)
		}
	})
}

// DialFrom opens a connection to a program of this machine's, over TCP or UDP, that
// comes from another machine's address: it goes in by the TUN, as that machine's own
// packets would, so that the program, and the firewall before it, see whose it is.
func (e *Engine) DialFrom(ctx context.Context, network string, from netip.Addr, to netip.AddrPort) (net.Conn, error) {
	return e.dialFrom(ctx, &own{network: network, from: netip.AddrPortFrom(from, 0), to: to})
}

func (e *Engine) dialFrom(ctx context.Context, f *own) (net.Conn, error) {
	network, to := f.network, f.to
	kind, proto := tcp.ProtocolNumber, ipv4.ProtocolNumber
	if network == "udp" {
		kind = udp.ProtocolNumber
	}
	if to.Addr().Is6() {
		proto = ipv6.ProtocolNumber
	}
	var wq waiter.Queue
	ep, err := e.stack.NewEndpoint(kind, proto, &wq)
	if err != nil {
		return nil, errf(network, err)
	}
	entry, made := waiter.NewChannelEntry(waiter.WritableEvents | waiter.EventErr | waiter.EventHUp)
	wq.EventRegister(&entry)
	defer wq.EventUnregister(&entry)
	if err = ep.Bind(tcpip.FullAddress{NIC: nicID, Addr: tcpip.AddrFromSlice(f.from.Addr().AsSlice()), Port: f.from.Port()}); err == nil {
		if at, e2 := ep.GetLocalAddress(); e2 == nil {
			f.from = netip.AddrPortFrom(f.from.Addr(), at.Port)
		}
		e.remember(f)
		err = ep.Connect(tcpip.FullAddress{NIC: nicID, Addr: tcpip.AddrFromSlice(to.Addr().AsSlice()), Port: to.Port()})
	}
	if _, waits := err.(*tcpip.ErrConnectStarted); waits {
		select {
		case <-made:
			err = ep.LastError()
		case <-ctx.Done():
			e.forget(f)
			ep.Close()
			return nil, ctx.Err()
		}
	}
	if err != nil {
		e.forget(f)
		ep.Close()
		return nil, errf(network+" to "+to.String(), err)
	}
	c := &Own{wq: &wq, ep: ep, e: e, f: f, still: make(chan struct{})}
	if network == "udp" {
		c.Conn = overUDP(&wq, ep)
	} else {
		c.Conn = overTCP(&wq, ep)
	}
	return c, nil
}

// Close releases the stack.
func (e *Engine) Close() {
	e.closeOnce.Do(func() {
		e.ep.Attach(nil) // of a stack that is closed the first fragment takes a lock for good, and the next waits for that
		e.mu.Lock()
		e.cancel()
		e.mu.Unlock()
		e.ep.Close()
		e.stack.Close()
		e.relays.Wait()
	})
}

// Snapshot returns the engine counters.
func (e *Engine) Snapshot() Stats {
	return Stats{TCP: e.cTCP.Load(), UDP: e.cUDP.Load(), DialFail: e.cDialFail.Load()}
}

func (e *Engine) onTCP(r *tcp.ForwarderRequest) {
	if memory.Full() || !memory.Take(connectionCost) {
		r.Complete(false) // without a word: the program asks again in a second
		return
	}
	id := r.ID()
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		r.Complete(true) // send RST
		return
	}
	r.Complete(false)
	go e.relay("tcp", overTCP(&wq, ep), id)
}

const connectionCost = 64 << 10 // what a program's connection takes, with nothing on its way yet

func (e *Engine) onUDP(r *udp.ForwarderRequest) bool {
	if memory.Full() || !memory.Take(connectionCost) {
		return true // as lost
	}
	id := r.ID()
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		return false
	}
	ep.SocketOptions().SetReceiveBufferSize(ferry.Room/4, true) // of this program's own memory, on a phone too
	go e.relay("udp", overUDP(&wq, ep), id)
	return true
}

// relay dials the destination (bound to the physical NIC) and splices it with
// the terminated app connection.
func (e *Engine) relay(network string, app net.Conn, id stack.TransportEndpointID) {
	e.mu.Lock()
	if e.ctx.Err() != nil {
		e.mu.Unlock()
		_ = app.Close()
		return
	}
	e.relays.Add(1)
	e.mu.Unlock()
	defer e.relays.Done()
	defer app.Close()
	stopApp := context.AfterFunc(e.ctx, func() { _ = app.Close() })
	defer stopApp()
	of := context.WithValue(e.ctx, sourceKey{}, srcOf(id))
	if c, ok := app.(stackTCP); ok {
		of = context.WithValue(of, sentKey{}, c.sent)
	}
	if w, ok := e.dialer.(Waiter); ok && w.Wait(of, network, dstOf(id)) != nil {
		e.cDialFail.Add(1)
		return
	}
	ctx, cancel := context.WithTimeout(of, e.dialTO)
	remote, err := e.dialer.DialContext(ctx, network, dstOf(id))
	cancel()
	if err != nil {
		e.cDialFail.Add(1)
		return
	}
	defer remote.Close()
	stopRemote := context.AfterFunc(e.ctx, func() { _ = remote.Close() })
	defer stopRemote()
	if network == "tcp" {
		e.cTCP.Add(1)
		ferry.Join(app, remote)
		return
	}
	e.cUDP.Add(1)
	ferry.MakeRoom(remote)
	over := make(chan struct{})
	go func() { defer close(over); copyIdle(app, remote, udpRelayIdle) }()
	copyIdle(remote, app, udpRelayIdle)
	<-over
}

// copyIdle copies src->dst, one datagram after another, until none has come for idle:
// UDP never says that it is done. It closes both then, which ends the opposite direction.
func copyIdle(dst, src net.Conn, idle time.Duration) {
	defer dst.Close()
	quiet := time.AfterFunc(idle, func() { _ = src.Close() })
	defer quiet.Stop()
	for {
		var werr error
		err := ferry.Datagram(src, func(p []byte) {
			quiet.Reset(idle)
			_, werr = dst.Write(p)
		})
		if err != nil || werr != nil {
			return // EOF, idle too long, or closed
		}
	}
}

// dstOf renders the destination a flow was opened to: in gVisor's forwarder the
// connection's LocalAddress/LocalPort is the address the app dialed.
func dstOf(id stack.TransportEndpointID) string {
	ip := net.IP(id.LocalAddress.AsSlice())
	return net.JoinHostPort(ip.String(), strconv.Itoa(int(id.LocalPort)))
}

// srcOf is where the application's end is: the stack's remote one.
func srcOf(id stack.TransportEndpointID) netip.AddrPort {
	a, _ := netip.AddrFromSlice(id.RemoteAddress.AsSlice())
	return netip.AddrPortFrom(a, id.RemotePort)
}

func errf(what string, e tcpip.Error) error {
	return &stackError{what: what, msg: e.String()}
}

type stackError struct{ what, msg string }

func (e *stackError) Error() string { return "netstack: " + e.what + ": " + e.msg }
