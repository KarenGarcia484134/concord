// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"log"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Concord: a client that moves to a new session with a relay in a chain keeps the
// chain behind it: its new session takes the old one's segment to the next
// hop, so that nothing is made again further on and the service at the end
// sees the port it knew; and the segment's status reaches the client on the
// session it has moved to.
func TestAChainKeepsItsSegmentWhenItsClientMoves(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := Config{
		PSK: crypto.DerivePSK("moving chain test pre-shared key, long"),
		Win: sizing.Window{Lo: 312, Hi: 532}, MaxWire: 1452, Policy: sizing.Auto,
		Idle: 30 * time.Second, Measure: true, // a segment says of itself what it has measured
	}
	service, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	var mu sync.Mutex
	ports := map[int]bool{}
	go func() { // an echo that notes where its datagrams come from
		b := make([]byte, maxDatagram)
		for {
			n, a, err := service.ReadFromUDP(b)
			if err != nil {
				return
			}
			mu.Lock()
			ports[a.Port] = true
			mu.Unlock()
			_, _ = service.WriteToUDP(b[:n], a)
		}
	}()
	srv := udpListen(t)
	defer srv.Close()
	go NewServer(srv, service.LocalAddr().(*net.UDPAddr), cfg).Run(ctx)
	var midLog syncBuffer
	upCfg := cfg
	upCfg.Logger = log.New(&midLog, "", 0)
	mid := udpListen(t)
	defer mid.Close()
	relay := NewMiddle(mid, srv.LocalAddr().(*net.UDPAddr), cfg, upCfg)
	go relay.Run(ctx)
	local := udpListen(t)
	defer local.Close()
	cli := NewClient(local, mid.LocalAddr().(*net.UDPAddr), cfg, 0)
	if err := cli.Start(ctx); err != nil {
		t.Fatal(err)
	}
	app, err := net.DialUDP("udp", nil, local.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	echoed := func(what string) {
		t.Helper()
		buf := make([]byte, 2048)
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
			_, _ = app.Write([]byte(what))
			_ = app.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			if n, err := app.Read(buf); err == nil && string(buf[:n]) == what {
				return
			}
		}
		t.Fatalf("%s: no echo through the chain", what)
	}
	status := func(what string) {
		t.Helper()
		cli.mu.Lock()
		cli.hops = nil // what the segment said of itself so far
		cli.mu.Unlock()
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
			cli.Hops() // 310 reports downstream hops on demand.
			echoed(what)
			cli.mu.Lock()
			said := len(cli.hops) > 0
			cli.mu.Unlock()
			if said {
				return
			}
		}
		t.Errorf("%s: the segment's status did not reach the client", what)
	}
	echoed("on the first session")
	status("on the first session")
	time.Sleep(1600 * time.Millisecond) // a session under 1.5 s old is left alone
	session := func() uint32 {
		cli.mu.Lock()
		defer cli.mu.Unlock()
		return cli.link.ID()
	}
	before := session()
	cli.reconnect()
	if session() == before {
		t.Fatal("the client made no new session")
	}
	echoed("on the second session")
	time.Sleep(6 * time.Second) // the old wire is let go
	echoed("after the old session's wire was let go")
	status("after the old session's wire was let go")
	mu.Lock()
	seen := len(ports)
	mu.Unlock()
	if seen != 1 {
		t.Errorf("the service at the end saw %d source ports", seen)
	}
	if ups := strings.Count(midLog.String(), "tunnel up"); ups < 1 || ups > 2 {
		// One for the kept segment; the second hop made for the new session may
		// either cancel during handshake once inPlaceOf closes it or finish
		// before inPlaceOf arrives and then be let go.
		t.Errorf("the relay's segment came up %d times:\n%s", ups, midLog.String())
	}
}
