// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !ios

package faketcp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// This file is the OS plumbing for the fake-TCP wire on a Mac, of a client's alone. It needs root,
// and no driver nor rule of the system's firewall:
//
//   - A raw socket sends TCP there, but is given none. It is the driver, and a capture (BPF) the
//     monitor: what comes is read there, that of our flow alone, before the system's TCP has it.
//   - The system's TCP answers a segment for a port that nobody has with a RST. One for a port that a
//     socket has which neither listens nor connects it drops without a word (tcp_input,
//     TCPS_CLOSED): so there is such a one (hold).

// rawSock is the way in, the way out, and the socket that has our port.
type rawSock struct {
	in, out, held int // -1: there is none
	news          int // a kqueue, the doorbell: there is something to read, or another deadline, or the end. (Go's own takes no capture.)
	six           bool
	link          int // bytes of a frame ahead of its IP header
	ports         portRange
	to            unix.Sockaddr
	until         atomic.Pointer[time.Time] // when a read is to give up
	closed        atomic.Bool
	using         sync.RWMutex // held to read and to send; and by close alone, to close them

	// One goroutine reads at a time.
	buf  []byte
	left []byte // of what was read, not yet looked at
}

// captureRoom is what may wait to be read, twice over: as much as the system gives (debug.bpf_maxbufsize).
const captureRoom = 512 << 10

// openRawSock opens a client's wire, for one port that it alone has.
func openRawSock(local netip.Addr, port uint16, peer netip.AddrPort) (*rawSock, error) {
	s := &rawSock{in: -1, out: -1, held: -1, news: -1, six: local.Is6(), ports: onePort(port), to: at(peer.Addr(), 0)}
	err := s.open(local, port, peer)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("faketcp: %w", err)
	}
	return s, nil
}

func (s *rawSock) open(local netip.Addr, port uint16, peer netip.AddrPort) (err error) {
	family, here := unix.AF_INET, at(local, port)
	if s.six {
		family = unix.AF_INET6
	}
	if s.held, err = unix.Socket(family, unix.SOCK_STREAM, 0); err != nil {
		return err
	}
	unix.CloseOnExec(s.held)
	if err := unix.Bind(s.held, here); err == unix.EADDRINUSE {
		return fmt.Errorf("port %d: %w", port, ErrPortUsed)
	} else if err != nil {
		return fmt.Errorf("port %d: %w", port, err)
	}
	if s.out, err = unix.Socket(family, unix.SOCK_RAW, unix.IPPROTO_TCP); err != nil {
		return fmt.Errorf("raw socket (needs root): %w", err)
	}
	unix.CloseOnExec(s.out)
	if s.six {
		err = errors.Join(unix.Bind(s.out, at(local, 0)), // the sums are by this address
			unix.SetsockoptInt(s.out, unix.IPPROTO_IPV6, unix.IPV6_DONTFRAG, 1))
	} else {
		err = unix.SetsockoptInt(s.out, unix.IPPROTO_IP, unix.IP_HDRINCL, 1)
	}
	if err != nil {
		return fmt.Errorf("raw socket: %w", err)
	}
	_ = unix.SetsockoptInt(s.out, unix.SOL_SOCKET, unix.SO_SNDBUF, 1<<20)
	return s.capture(local, port, peer)
}

func at(a netip.Addr, port uint16) unix.Sockaddr {
	if a.Is4() {
		return &unix.SockaddrInet4{Port: int(port), Addr: a.As4()}
	}
	return &unix.SockaddrInet6{Port: int(port), Addr: a.As16()}
}

// capture has what comes from peer to port read off the interface that has the address local, and what is sent leave by that
// one: a raw socket goes by the default route else, and where that is another VPN's the system drops it without a word.
func (s *rawSock) capture(local netip.Addr, port uint16, peer netip.AddrPort) error {
	iface, index, err := interfaceOf(local)
	if err != nil {
		return err
	}
	if s.six {
		err = unix.SetsockoptInt(s.out, unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, index)
	} else {
		err = unix.SetsockoptInt(s.out, unix.IPPROTO_IP, unix.IP_BOUND_IF, index)
	}
	if err != nil {
		return fmt.Errorf("raw socket on %s: %w", iface, err)
	}
	for i := 0; ; i++ { // each is one program's
		if s.in, err = unix.Open(fmt.Sprintf("/dev/bpf%d", i), unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0); err != unix.EBUSY {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("/dev/bpf (needs root): %w", err)
	}
	n, err := syscall.SetBpfBuflen(s.in, captureRoom)
	if err == nil {
		err = syscall.SetBpfInterface(s.in, iface)
	}
	link := 0
	if err == nil {
		link, err = syscall.BpfDatalink(s.in)
	}
	if err == nil {
		s.link, err = aheadOf(link)
	}
	var flow []bpf.RawInstruction
	if err == nil {
		flow, err = flowFilter(s.link, peer, port)
	}
	if err == nil {
		s.buf = make([]byte, n)
		prog := make([]syscall.BpfInsn, len(flow))
		for i, f := range flow {
			prog[i] = syscall.BpfInsn{Code: f.Op, Jt: f.Jt, Jf: f.Jf, K: f.K}
		}
		err = errors.Join(syscall.SetBpf(s.in, prog), syscall.SetBpfImmediate(s.in, 1), unix.IoctlSetPointerInt(s.in, unix.BIOCSSEESENT, 0))
	}
	if err == nil {
		if s.news, err = unix.Kqueue(); err == nil {
			unix.CloseOnExec(s.news)
			_, err = unix.Kevent(s.news, []unix.Kevent_t{
				{Ident: uint64(s.in), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD},
				{Filter: unix.EVFILT_USER, Flags: unix.EV_ADD | unix.EV_CLEAR},
			}, nil, nil)
		}
	}
	if err != nil {
		return fmt.Errorf("capture on %s: %w", iface, err)
	}
	return nil
}

func interfaceOf(a netip.Addr) (name string, index int, err error) {
	all, err := net.Interfaces()
	if err != nil {
		return "", 0, err
	}
	for _, i := range all {
		on, _ := i.Addrs()
		for _, has := range on {
			if p, err := netip.ParsePrefix(has.String()); err == nil && p.Addr() == a.WithZone("") {
				return i.Name, i.Index, nil
			}
		}
	}
	return "", 0, fmt.Errorf("no interface has the address %v", a)
}

// aheadOf is what is ahead of the IP header on a link of this kind.
func aheadOf(link int) (int, error) {
	switch link {
	case unix.DLT_EN10MB:
		return 14, nil
	case unix.DLT_NULL, unix.DLT_LOOP:
		return 4, nil
	case unix.DLT_RAW:
		return 0, nil
	}
	return 0, fmt.Errorf("it is a link of kind %d", link)
}

// next is the next packet of the flow, good until the next call.
func (s *rawSock) next() (segment, []byte, error) {
	s.using.RLock()
	defer s.using.RUnlock()
	for {
		if seg, pkt := s.ofBatch(); pkt != nil {
			return seg, pkt, nil
		}
		err := s.over()
		if err == nil {
			err = s.read()
		}
		if err == nil && len(s.left) == 0 { // as a rule there is more already, and nobody has to be asked
			err = s.wait()
		}
		if err != nil {
			return segment{}, nil, err
		}
	}
}

// ready is what next is where one is there already, and does not wait where none is.
func (s *rawSock) ready() (segment, bool) {
	s.using.RLock()
	defer s.using.RUnlock()
	for {
		if seg, pkt := s.ofBatch(); pkt != nil {
			return seg, true
		}
		if s.closed.Load() || s.read() != nil || len(s.left) == 0 {
			return segment{}, false
		}
	}
}

// read takes all that is there by now, if anything is.
func (s *rawSock) read() error {
	n, err := unix.Read(s.in, s.buf)
	s.left = s.buf[:max(n, 0)]
	if err == unix.EAGAIN || err == unix.EINTR {
		return nil
	}
	return err
}

// over is why nothing more is to be read: that it is closed, or that a read is to give up.
func (s *rawSock) over() error {
	if s.closed.Load() {
		return errClosed
	}
	if t := s.until.Load(); t != nil && !t.IsZero() && !time.Now().Before(*t) {
		return os.ErrDeadlineExceeded
	}
	return nil
}

// wait waits until there is something to read.
func (s *rawSock) wait() error {
	for {
		if err := s.over(); err != nil {
			return err
		}
		var most *unix.Timespec
		if t := s.until.Load(); t != nil && !t.IsZero() {
			left := unix.NsecToTimespec(max(0, int64(time.Until(*t))))
			most = &left
		}
		var come [2]unix.Kevent_t
		n, err := unix.Kevent(s.news, nil, come[:], most)
		if err != nil && err != unix.EINTR {
			return err
		}
		for _, e := range come[:max(n, 0)] {
			if e.Filter == unix.EVFILT_READ {
				return nil
			}
		}
	}
}

// wake has a read that waits look at until and closed.
func (s *rawSock) wake() {
	_, _ = unix.Kevent(s.news, []unix.Kevent_t{{Filter: unix.EVFILT_USER, Fflags: unix.NOTE_TRIGGER}}, nil, nil)
}

// ofBatch is the next packet of the flow in what was read last.
func (s *rawSock) ofBatch() (segment, []byte) {
	for len(s.left) >= int(unsafe.Sizeof(unix.BpfHdr{})) {
		h := (*unix.BpfHdr)(unsafe.Pointer(&s.left[0]))
		from := int(h.Hdrlen)
		to := from + int(h.Caplen)
		if to > len(s.left) || from+s.link > to {
			break
		}
		pkt := s.left[from+s.link : to]
		s.left = s.left[min((to+3)&^3, len(s.left)):]
		if seg, err := parse(pkt); err == nil && s.ports.has(seg.dstPort) {
			return seg, pkt
		}
	}
	s.left = nil
	return segment{}, nil
}

// send sends a whole IP+TCP packet to our peer; the system routes it.
func (s *rawSock) send(_ netip.Addr, pkt []byte) error { return s.write(pkt, nil) }

// write sends a packet whose headers, and what it carries, lie apart.
func (s *rawSock) write(hdr, data []byte) error {
	s.using.RLock()
	defer s.using.RUnlock()
	if s.closed.Load() {
		return errClosed
	}
	var ip [ipv4HdrLen]byte
	parts := [3][]byte{nil, hdr[min(ipv6HdrLen, len(hdr)):], data} // over IPv6 the system makes the IP header
	if !s.six {
		copy(ip[:], hdr)
		for _, i := range [2]int{2, 6} { // the length, and the word of the fragment: as this machine has numbers
			binary.NativeEndian.PutUint16(ip[i:], binary.BigEndian.Uint16(hdr[i:]))
		}
		parts = [3][]byte{ip[:], hdr[ipv4HdrLen:], data}
	}
	if _, err := unix.SendmsgBuffers(s.out, parts[:], nil, s.to, 0); err != nil && err != unix.ENOBUFS { // then a queue is full, and it is lost
		return err
	}
	return nil
}

// sendRun sends datagrams on e's connection.
func (s *rawSock) sendRun(e *Endpoint, data [][]byte, _ bool) error {
	for i, d := range data {
		var hdr [1][hdrMost]byte
		long := e.seal(hdr[:], data[i:i+1], false)
		if long == 0 {
			return errNotUp
		}
		if err := s.write(hdr[0][:long], d); err != nil {
			return err
		}
	}
	return nil
}

func (s *rawSock) setReadDeadline(t time.Time) error {
	s.until.Store(&t)
	s.using.RLock()
	defer s.using.RUnlock()
	if !s.closed.Load() {
		s.wake()
	}
	return nil
}

// close ends the wire, and a read of it that waits.
func (s *rawSock) close() {
	if s.closed.Swap(true) {
		return
	}
	s.wake()
	s.using.Lock()
	defer s.using.Unlock()
	for _, fd := range []int{s.in, s.out, s.held, s.news} {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	}
}

// loosen is for Linux, whose own connection tracking would look at our segments.
func loosen(*Endpoint) {}

// ListenPorts is unsupported on a Mac: serving fake TCP is left to Linux.
func ListenPorts(netip.Addr, uint16, uint16) (WirePacketConn, error) { return nil, ErrUnsupported }
