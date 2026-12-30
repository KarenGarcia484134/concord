// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/link"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func probeCfg() Config {
	return Config{
		PSK:     crypto.DerivePSK("probe test pre-shared key, long enough"),
		Win:     sizing.Window{Lo: 312, Hi: 532},
		MaxWire: 1452,
		Policy:  sizing.Auto,
		Idle:    30 * time.Second,
	}
}

// Concord: confirming either retried handshake retires only its unconfirmed sibling.
func TestHandshakeRetryClosesUnconfirmedSession(t *testing.T) {
	for _, tc := range []struct {
		name                string
		single, winnerFirst bool
	}{
		{"multi/first_wins", false, true},
		{"multi/second_wins", false, false},
		{"single/first_wins", true, true},
		{"single/second_wins", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cfg := probeCfg()
			cfg.without = crypto.CapPQ
			wire := udpListen(t)
			defer wire.Close()
			server := NewServer(wire, wire.LocalAddr().(*net.UDPAddr), cfg)
			server.single = tc.single
			defer server.closeAllSessions()
			addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9000}
			adopt := func() (*serverSession, *link.Link) {
				t.Helper()
				init, err := cfg.newInitiator(false)
				if err != nil {
					t.Fatal(err)
				}
				hello, err := init.Hello()
				if err != nil {
					t.Fatal(err)
				}
				reply, session, key, err := server.keys.accept(cfg, hello, -1, addr)
				if err != nil {
					t.Fatal(err)
				}
				server.adopt(ctx, session, worn{key: key, as: bare}, "", addr, func(*serverSession) error { return nil })
				server.mu.Lock()
				result := server.sessions[session.ID()]
				server.mu.Unlock()
				if result == nil {
					t.Fatal("handshake was not adopted")
				}
				var client *crypto.Session
				for _, pkt := range reply {
					client, err = init.Finish(pkt)
					if err == nil {
						break
					}
					if !errors.Is(err, crypto.ErrMore) {
						t.Fatal(err)
					}
				}
				if client == nil {
					t.Fatal("handshake did not finish")
				}
				l, err := link.New(client, cfg.Win, cfg.MaxWire, cfg.Policy)
				if err != nil {
					t.Fatal(err)
				}
				return result, l
			}
			first, firstLink := adopt()
			second, secondLink := adopt()
			// Both remain open until the client confirms which answer it accepted.
			select {
			case <-first.done:
				t.Fatal("first session retired before confirmation")
			default:
			}
			winner, winnerLink, loser := second, secondLink, first
			if tc.winnerFirst {
				winner, winnerLink, loser = first, firstLink, second
			}
			server.handle(ctx, winnerLink.Keepalive(), addr, winner, wire, false)
			if winner.adoption.Load() != adoptionConfirmed {
				t.Fatal("winner was not confirmed by its first packet")
			}
			if tc.single && server.current.Load() != winner {
				t.Fatal("single-client server did not adopt the confirmed session")
			}
			select {
			case <-loser.done:
			default:
				t.Fatal("confirmation did not retire unconfirmed sibling")
			}
			third, _ := adopt()
			server.mu.Lock()
			defer server.mu.Unlock()
			if len(server.sessions) != 2 || server.sessions[winner.link.ID()] != winner || server.sessions[third.link.ID()] != third {
				t.Fatalf("confirmed and current session should remain, got %d sessions", len(server.sessions))
			}
		})
	}
}

// Concord: the first answer can win after its retry has already left.
func TestLateAnswerToAnEarlierHandshakeIsTaken(t *testing.T) {
	cfg := probeCfg()
	cfg.without = crypto.CapPQ
	wire := udpListen(t)
	defer wire.Close()
	addr := wire.LocalAddr().(*net.UDPAddr)
	client, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	result := make(chan error, 1)
	go func() {
		_, _, err := handshakeOver(client, cfg, handshakeRetry)
		result <- err
	}()
	deadline := time.Now().Add(3 * handshakeRetry)
	_ = wire.SetReadDeadline(deadline)
	var first, retry [2048]byte
	n, peer, err := wire.ReadFromUDP(first[:])
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := wire.ReadFromUDP(retry[:]); err != nil {
		t.Fatalf("waiting for the retry: %v", err)
	}
	reply, _, _, err := newKeyring(cfg).accept(cfg, first[:n], -1, peer)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkt := range reply {
		if _, err := wire.WriteToUDP(pkt, peer); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Until(deadline)):
		t.Fatal("the answer to the first handshake was not taken")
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
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled handshake returned %v", err)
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
