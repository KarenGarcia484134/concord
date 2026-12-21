// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
)

// dialThrough dials a server through a wireLog and reports how long the dial
// took. The post-quantum exchange is left out: these tests are about the two
// datagrams before it.
func dialThrough(t *testing.T, log *wireLog) (time.Duration, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := probeCfg()
	cfg.noPQ = true
	srvConn := udpListen(t)
	t.Cleanup(func() { srvConn.Close() })
	go NewServer(srvConn, startEcho(ctx, t), cfg).Run(ctx)
	log.conn, log.server = udpListen(t), srvConn.LocalAddr().(*net.UDPAddr)
	go log.run(ctx)

	began := time.Now()
	w, l, err := dialHandshake(log.conn.LocalAddr().(*net.UDPAddr), cfg, nil)
	took := time.Since(began)
	if err == nil {
		// The session returned is one the server holds: a datagram under it is taken.
		if _, werr := w.Write(l.Keepalive()); werr != nil {
			t.Fatal(werr)
		}
		w.Close()
	}
	return took, err
}

// The path loses the handshake-init, or the server's answer to it: the client
// sends another after handshakeRetry, and the dial succeeds then rather
// than after the whole timeout.
func TestHandshakeIsSentAgainWhenNotAnswered(t *testing.T) {
	for _, tc := range []struct {
		name string
		drop func(toClient bool, i int) bool
		sent int // handshake-inits the client must have sent
	}{
		{"the init is lost", func(toClient bool, i int) bool { return !toClient && i == 0 }, 2},
		{"the answer is lost", func(toClient bool, i int) bool { return toClient && i == 0 }, 2},
		{"the first three inits are lost", func(toClient bool, i int) bool { return !toClient && i < 3 }, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &wireLog{drop: tc.drop}
			took, err := dialThrough(t, log)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			// Concord: leave scheduling headroom beyond the exponential retry intervals.
			limit := map[int]time.Duration{2: time.Second, 4: 4800 * time.Millisecond}[tc.sent]
			if took > limit {
				t.Fatalf("the dial took %v, want under %v", took, limit)
			}
			up, _ := log.snapshot()
			inits := 0
			for _, pkt := range up {
				if len(pkt) >= 4 && pkt[0]|pkt[1]|pkt[2]|pkt[3] == 0 {
					inits++
				}
			}
			if inits != tc.sent {
				t.Fatalf("the client sent %d handshake-inits, want %d", inits, tc.sent)
			}
		})
	}
}

// An answer that comes after the client has sent its next init is still an
// answer: the client keeps every handshake it began and finishes whichever is
// answered. Here the second init never arrives, and the answer to the first
// comes 800 ms late.
func TestLateAnswerToAnEarlierHandshakeIsTaken(t *testing.T) {
	log := &wireLog{
		drop: func(toClient bool, i int) bool { return !toClient && i == 1 },
		hold: func(toClient bool, i int) time.Duration {
			if toClient && i == 0 {
				return 800 * time.Millisecond
			}
			return 0
		},
	}
	took, err := dialThrough(t, log)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if took < 700*time.Millisecond || took > 1300*time.Millisecond {
		t.Fatalf("the dial took %v; the only answer on the path arrived at about 800 ms, and the third init leaves at 1800", took)
	}
}

// Nothing answers at all: the dial ends at the timeout, having kept trying.
func TestHandshakeGivesUpAtTheTimeout(t *testing.T) {
	old := handshakeTimeout
	handshakeTimeout = 900 * time.Millisecond
	defer func() { handshakeTimeout = old }()
	log := &wireLog{drop: func(toClient bool, i int) bool { return !toClient }}
	took, err := dialThrough(t, log)
	if err == nil || !isTimeout(err) {
		t.Fatalf("dial: %v, want a timeout", err)
	}
	if took < 850*time.Millisecond || took > 1500*time.Millisecond {
		t.Fatalf("gave up after %v; the timeout is %v", took, handshakeTimeout)
	}
	if up, _ := log.snapshot(); len(up) != 2 {
		t.Fatalf("the client sent %d handshake-inits in %v, want 2 (at 0 and 600 ms)", len(up), handshakeTimeout)
	}
}

// Concord: confirming either retried handshake retires only its unconfirmed sibling.
func TestHandshakeRetryClosesUnconfirmedSession(t *testing.T) {
	for _, winnerFirst := range []bool{true, false} {
		name := "second_wins"
		if winnerFirst {
			name = "first_wins"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			cfg := Config{PSK: crypto.DerivePSK("handshake retry test"), MaxWire: 1452}
			wire := udpListen(t)
			defer wire.Close()
			server := NewServer(wire, wire.LocalAddr().(*net.UDPAddr), cfg)
			defer server.closeAllSessions()
			addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9000}
			adopt := func() *serverSession {
				t.Helper()
				init, err := crypto.NewInitiator(cfg.PSK)
				if err != nil {
					t.Fatal(err)
				}
				hello, err := init.Hello()
				if err != nil {
					t.Fatal(err)
				}
				_, session, key, err := server.keys.accept(cfg, hello, -1, addr)
				if err != nil {
					t.Fatal(err)
				}
				var result *serverSession
				server.adopt(ctx, session, key, addr, func(s *serverSession) error {
					result = s
					return nil
				})
				if result == nil {
					t.Fatal("handshake was not adopted")
				}
				return result
			}
			first, second := adopt(), adopt()
			// Both remain open until the client confirms which answer it accepted.
			select {
			case <-first.done:
				t.Fatal("first session retired before confirmation")
			default:
			}
			winner, loser := second, first
			if winnerFirst {
				winner, loser = first, second
			}
			if !winner.adoption.CompareAndSwap(adoptionPending, adoptionConfirmed) {
				t.Fatal("winner was not pending")
			}
			server.retirePendingSiblings(winner)
			select {
			case <-loser.done:
			default:
				t.Fatal("confirmation did not retire unconfirmed sibling")
			}
			third := adopt()
			server.mu.Lock()
			defer server.mu.Unlock()
			if len(server.sessions) != 2 || server.sessions[winner.link.ID()] != winner || server.sessions[third.link.ID()] != third {
				t.Fatalf("confirmed and current session should remain, got %d sessions", len(server.sessions))
			}
		})
	}
}

func TestHandshakeCancelsPromptlyOnContextDone(t *testing.T) {
	blocked, local := udpListen(t), udpListen(t)
	defer blocked.Close()
	defer local.Close()
	cfg := probeCfg()
	client := NewClient(local, blocked.LocalAddr().(*net.UDPAddr), cfg, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := client.Start(ctx)
	took := time.Since(start)
	if err == nil {
		t.Fatal("expected cancelled handshake to fail")
	}
	if took > time.Second {
		t.Fatalf("handshake took %v to cancel on context deadline", took)
	}
}

func TestStartupRotatesPastAnUnresponsivePort(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	blocked, listener, local := udpListen(t), udpListen(t), udpListen(t)
	defer blocked.Close()
	defer listener.Close()
	defer local.Close()
	cfg := probeCfg()
	server := NewServer(listener, startEcho(ctx, t), cfg)
	go server.Run(ctx)
	addresses := []*net.UDPAddr{blocked.LocalAddr().(*net.UDPAddr), listener.LocalAddr().(*net.UDPAddr)}
	client := NewMultiClient(local, addresses, cfg, 0)
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if client.currentServer().Port != addresses[1].Port {
		t.Fatal("startup did not move to the second port")
	}
}
