// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/link"
	"github.com/AFK-in-RL/tsubasa/mesh"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func udpListen(t testing.TB) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	setUDPBuffers(c) // as ListenUDP gives the commands' wire sockets
	return c
}

// startEcho launches a UDP echo server that mirrors every datagram back to its
// sender until ctx is cancelled.
func startEcho(ctx context.Context, t testing.TB) *net.UDPAddr {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer c.Close()
		b := make([]byte, maxDatagram)
		for {
			if ctx.Err() != nil {
				return
			}
			_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, a, err := c.ReadFromUDP(b)
			if err != nil {
				continue
			}
			_, _ = c.WriteToUDP(b[:n], a)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr)
}

// One cut of a flow that the server began is no proof that this does not help: the next finds out at once, and those after it each
// after as long as it has been so, up to knockAgain.
func TestKnockCutIsTriedAgain(t *testing.T) {
	s, start, off := new(Sites), time.Now().Add(-time.Hour), atPort(byServer, 443)
	for _, c := range []struct{ after, rests time.Duration }{{0, 0}, {2 * time.Second, 2 * time.Second}, {5 * time.Second, 5 * time.Second}, {30 * time.Minute, knockAgain}} {
		fell, rests := start.Add(c.after), time.Duration(0)
		s.cut("kind", byServer, 443, 18, fell.Add(-time.Second), fell)
		if at, is := s.far("kind").Off[off]; is {
			rests = at.Add(knockAgain).Sub(fell)
		}
		if rests != c.rests {
			t.Errorf("cut %v after the first: not asked for during %v, want %v", c.after, rests, c.rests)
		}
	}
}

func TestRelayEchoEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := Config{
		PSK:     crypto.DerivePSK("integration test pre-shared key, long"),
		Win:     sizing.Window{Lo: 312, Hi: 532},
		MaxWire: 1452,
		Policy:  sizing.Auto,
		Idle:    30 * time.Second,
	}

	upstream := startEcho(ctx, t)

	srvConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srvConn.Close()
	go NewServer(srvConn, upstream, cfg).Run(ctx)

	localConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer localConn.Close()
	cli := NewClient(localConn, srvConn.LocalAddr().(*net.UDPAddr), cfg, 0)
	if err := cli.Start(ctx); err != nil {
		t.Fatalf("client start: %v", err)
	}

	app, err := net.DialUDP("udp", nil, localConn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	// 500 B lands inside [312,532] -> must be padded; 8000 B -> must be split.
	for _, n := range []int{500, 1, 50, 200, 533, 1500, 8000} {
		msg := make([]byte, n)
		for i := range msg {
			msg[i] = byte(i*7 + n)
		}
		if _, err := app.Write(msg); err != nil {
			t.Fatalf("n=%d write: %v", n, err)
		}
		_ = app.SetReadDeadline(time.Now().Add(3 * time.Second))
		got := make([]byte, maxDatagram)
		r, err := app.Read(got)
		if err != nil {
			t.Fatalf("n=%d read: %v", n, err)
		}
		if !bytes.Equal(got[:r], msg) {
			t.Fatalf("n=%d echo mismatch: got %d bytes", n, r)
		}
	}
}

type recordedWrite struct {
	b  []byte
	to *net.UDPAddr
}

type recordWire struct {
	local  *net.UDPAddr
	mu     sync.Mutex
	writes []recordedWrite
}

func (w *recordWire) ReadFromUDP([]byte) (int, *net.UDPAddr, error) { return 0, nil, errUpTimeout }
func (w *recordWire) SetReadDeadline(time.Time) error               { return nil }
func (w *recordWire) LocalAddr() net.Addr                           { return w.local }
func (w *recordWire) Close() error                                  { return nil }
func (w *recordWire) WriteToUDP(b []byte, addr *net.UDPAddr) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cp := *addr
	cp.IP = append(net.IP(nil), addr.IP...)
	w.writes = append(w.writes, recordedWrite{b: bytes.Clone(b), to: &cp})
	return len(b), nil
}
func (w *recordWire) take() []recordedWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.writes
	w.writes = nil
	return out
}

type noopKnockTun struct{}

func (noopKnockTun) Read([]byte) (int, error)        { return 0, errUpTimeout }
func (noopKnockTun) Write(b []byte) (int, error)     { return len(b), nil }
func (noopKnockTun) SetReadDeadline(time.Time) error { return nil }

func testKnockLinkPair(t *testing.T, psk []byte) (cli, srv *link.Link) {
	t.Helper()
	ini, err := crypto.NewInitiator(psk)
	if err != nil {
		t.Fatal(err)
	}
	ini.Announce(crypto.Capabilities &^ crypto.CapPQ)
	hello, err := ini.Hello()
	if err != nil {
		t.Fatal(err)
	}
	resp, srvSess, err := crypto.NewResponder(psk).Accept(hello)
	if err != nil {
		t.Fatal(err)
	}
	cliSess, err := ini.Finish(resp)
	if err != nil {
		t.Fatal(err)
	}
	cli, err = link.New(cliSess, sizing.Window{}, 1452, sizing.Auto)
	if err != nil {
		t.Fatal(err)
	}
	srv, err = link.New(srvSess, sizing.Window{}, 1452, sizing.Auto)
	if err != nil {
		t.Fatal(err)
	}
	return cli, srv
}

func TestKnockBoundaries(t *testing.T) {
	const srvPort = 4433
	psk := bytes.Repeat([]byte{0x55}, 32)
	wire := &recordWire{local: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: srvPort}}
	s := NewServer(wire, nil, Config{
		PSK:     psk,
		MaxWire: 1452,
		Idle:    30 * time.Second,
		Knock:   true,
		Logger:  log.New(io.Discard, "", 0),
	})

	cli, srv := testKnockLinkPair(t, psk)
	home := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50000}
	ss := &serverSession{link: srv, peer: home, done: make(chan struct{})}

	// 1. knockFor sends knocks to the current peer address, including after NAT roaming.
	s.knockFor(ss, []frame.Knock{{Port: 51000, Server: srvPort, Nonce: 1}}, home)
	got := wire.take()
	if len(got) != knockCopies {
		t.Fatalf("initial knock sent %d datagrams, want %d", len(got), knockCopies)
	}
	for _, w := range got {
		if !w.to.IP.Equal(home.IP) || w.to.Port != 51000 || len(w.b) != knockLen {
			t.Fatalf("unexpected knock datagram: to=%v len=%d", w.to, len(w.b))
		}
	}
	roamed := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 50002}
	s.knockFor(ss, []frame.Knock{{Port: 51001, Server: srvPort, Nonce: 2}}, roamed)
	got = wire.take()
	if len(got) != knockCopies || !got[0].to.IP.Equal(roamed.IP) || got[0].to.Port != 51001 {
		t.Fatalf("roamed knock sent %+v, want %d datagrams to %v:51001", got, knockCopies, roamed.IP)
	}

	// 2. IPv6 link-local Zone is preserved in knock destination.
	llAddr := &net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 50010, Zone: "eth0"}
	llSS := &serverSession{link: srv, peer: llAddr, done: make(chan struct{})}
	s.knockFor(llSS, []frame.Knock{{Port: 52000, Server: srvPort, Nonce: 3}}, llAddr)
	if got := wire.take(); len(got) != knockCopies || got[0].to.Zone != "eth0" || got[0].to.Port != 52000 {
		t.Fatalf("link-local knock lost zone: %+v", got)
	}

	// 3. handle ignores EventKnock arriving over a mesh byWay synthetic address.
	var stubMesh Mesh
	emptyDirect := map[mesh.ID]*nodeSession{}
	stubMesh.direct.Store(&emptyDirect)
	waySrv := NewServer(wire, nil, Config{
		PSK:     psk,
		MaxWire: 1452,
		Idle:    30 * time.Second,
		Knock:   true,
		Mesh:    &stubMesh,
		Logger:  log.New(io.Discard, "", 0),
	})
	wayAddr := &net.UDPAddr{IP: net.IP{0xfd, 'v', 'i', 'a', 0, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}, Port: 1}
	waySS := &serverSession{
		link: srv,
		worn: worn{key: waySrv.keys.list()[0]},
		up:   &hubUpstream{h: newTunHub(noopKnockTun{})},
		peer: wayAddr,
		done: make(chan struct{}),
	}
	cli.WantKnock(53000, srvPort)
	wayPkts, err := cli.Encode([]byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pkt := range wayPkts {
		waySrv.handle(context.Background(), pkt, wayAddr, waySS, nil, false)
	}
	for _, w := range wire.take() {
		if w.to.Port == 53000 {
			t.Fatalf("byWay EventKnock sent knock datagram to %v", w.to)
		}
	}

	// 4. handle forwards EventKnock on a direct UDP path to the requested destination port.
	cli2, srv2 := testKnockLinkPair(t, psk)
	directSS := &serverSession{
		link: srv2,
		worn: worn{key: s.keys.list()[0]},
		up:   &hubUpstream{h: newTunHub(noopKnockTun{})},
		peer: home,
		done: make(chan struct{}),
	}
	cli2.WantKnock(54000, srvPort)
	directPkts, err := cli2.Encode([]byte("d"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pkt := range directPkts {
		s.handle(context.Background(), pkt, home, directSS, wire, false)
	}
	knocksSent := 0
	for _, w := range wire.take() {
		if w.to.IP.Equal(home.IP) && w.to.Port == 54000 {
			if len(w.b) != knockLen {
				t.Fatalf("unexpected knock payload length %d, want %d", len(w.b), knockLen)
			}
			knocksSent++
		}
	}
	if knocksSent != knockCopies {
		t.Fatalf("direct handle EventKnock sent %d knock datagrams to port 54000, want %d", knocksSent, knockCopies)
	}

	// 5. carriedConfig disables Knock so carried servers cannot write knocks into sibling channels.
	if carried := carriedConfig(Config{Knock: true}); carried.Knock {
		t.Fatalf("carriedConfig left Knock enabled")
	}
	_, cw := NewCarrier(wire, Config{PSK: psk})
	cwire := cw.(*carriedWire)
	sibling := cwire.join()
	carriedSrv := NewServer(cwire, nil, carriedConfig(Config{PSK: psk, Knock: true, Logger: log.New(io.Discard, "", 0)}))
	carriedAddr := carriedPeer(sibling.id, 1)
	carriedSS := &serverSession{link: srv, peer: carriedAddr, done: make(chan struct{})}
	carriedSrv.knockFor(carriedSS, []frame.Knock{{Port: 2000, Server: uint16(carriedFar.Port), Nonce: 4}}, carriedAddr)
	select {
	case <-sibling.back:
		t.Fatalf("carried server injected knock into sibling carrier channel")
	default:
	}
}
