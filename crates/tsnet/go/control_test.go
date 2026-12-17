package main

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/metacubex/tailscale/ipn/ipnstate"
	"github.com/metacubex/tailscale/tailcfg"
)

func TestPingPeer(t *testing.T) {
	ip := netip.MustParseAddr("100.64.0.1")
	direct := &ipnstate.PingResult{Endpoint: "192.0.2.1:41641"}
	relay := &ipnstate.PingResult{DERPRegionCode: "sea"}
	latest := &ipnstate.PingResult{DERPRegionCode: "lax"}
	failed := &ipnstate.PingResult{Err: "unreachable"}
	tsmp := &ipnstate.PingResult{LatencySeconds: 0.02}
	const delay = 750 * time.Millisecond
	for _, tc := range []struct {
		name    string
		budget  time.Duration
		disco   []*ipnstate.PingResult // nil entry waits for the probe deadline
		tsmp    *ipnstate.PingResult   // nil means TSMP must not be attempted
		want    *ipnstate.PingResult
		elapsed time.Duration
	}{
		{"direct", 8 * time.Second, []*ipnstate.PingResult{direct}, nil, direct, 0},
		{"upgrade", 8 * time.Second, []*ipnstate.PingResult{relay, direct}, nil, direct, delay},
		{"six relays", 8 * time.Second, []*ipnstate.PingResult{relay, relay, relay, relay, relay, latest}, nil, latest, 5 * delay},
		{"deadline during delay", time.Second, []*ipnstate.PingResult{relay, latest}, nil, latest, time.Second},
		{"deadline during probe", time.Second, []*ipnstate.PingResult{relay, nil}, nil, relay, time.Second},
		{"later failure", 8 * time.Second, []*ipnstate.PingResult{relay, failed}, nil, relay, delay},
		{"disco error", 8 * time.Second, []*ipnstate.PingResult{failed}, tsmp, tsmp, 0},
		{"disco timeout", 8 * time.Second, []*ipnstate.PingResult{nil}, tsmp, tsmp, 3 * time.Second},
		{"both fail", 8 * time.Second, []*ipnstate.PingResult{failed}, failed, nil, 0},
		{"parent timeout", time.Second, []*ipnstate.PingResult{nil}, nil, nil, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				disco, fallback := tc.disco, tc.tsmp
				got, err := pingPeer(ctx, ip, func(probe context.Context, dst netip.Addr, kind tailcfg.PingType) (*ipnstate.PingResult, error) {
					if dst != ip || probe.Err() != nil {
						t.Fatalf("invalid ping to %v: %v", dst, probe.Err())
					}
					if kind == tailcfg.PingTSMP && len(disco) == 0 && fallback != nil {
						res := fallback
						fallback = nil
						return res, nil
					}
					if kind != tailcfg.PingDisco || len(disco) == 0 {
						t.Fatalf("unexpected ping: %v", kind)
					}
					res := disco[0]
					disco = disco[1:]
					if res == nil {
						<-probe.Done()
						return nil, probe.Err()
					}
					return res, nil
				})
				if got != tc.want || (err != nil) != (tc.want == nil) || len(disco) != 0 || fallback != nil {
					t.Fatalf("got %v, %v; remaining disco=%d fallback=%t", got, err, len(disco), fallback != nil)
				}
				if tc.want == nil && tc.tsmp == nil && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("lost parent deadline: %v", err)
				}
				if elapsed := time.Since(start); elapsed != tc.elapsed {
					t.Fatalf("elapsed %v, want %v", elapsed, tc.elapsed)
				}
			})
		})
	}
}
