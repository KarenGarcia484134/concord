package main

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestListenPacketWithFallback(t *testing.T) {
	bindErr, proxyErr := errors.New("bind failed"), errors.New("proxy failed")
	for _, tc := range []struct {
		name      string
		directErr error
		cancel    bool
		proxyErr  error
		wantCalls string
		wantErr   error
	}{
		{"direct", nil, false, nil, "D", nil},
		{"fallback", bindErr, false, nil, "DP", nil},
		{"cancel during bind", bindErr, true, nil, "D", context.Canceled},
		{"both fail", bindErr, false, proxyErr, "DP", proxyErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			const network, address = "udp6", "[::]:41641"
			socket := &net.UDPConn{}
			var calls string
			listener := func(path string, err error) func(context.Context, string, string) (net.PacketConn, error) {
				return func(gotCtx context.Context, gotNetwork, gotAddr string) (net.PacketConn, error) {
					if gotCtx != ctx || gotNetwork != network || gotAddr != address {
						t.Fatal("listener arguments changed")
					}
					calls += path
					if tc.cancel {
						cancel()
					}
					if err != nil {
						return nil, err
					}
					return socket, nil
				}
			}
			listen := listenPacketWithFallback(listener("D", tc.directErr), listener("P", tc.proxyErr))
			conn, err := listen(ctx, network, address)
			if calls != tc.wantCalls || !errors.Is(err, tc.wantErr) {
				t.Fatalf("calls=%q, err=%v", calls, err)
			}
			if tc.proxyErr != nil && !errors.Is(err, bindErr) {
				t.Fatalf("lost direct error: %v", err)
			}
			if (err == nil && conn != socket) || (err != nil && conn != nil) {
				t.Fatalf("unexpected socket: %v", conn)
			}
		})
	}
}
