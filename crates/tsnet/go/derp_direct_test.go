package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sagernet/tailscale/tailcfg"
)

const derpTestAddr = "relay.test:443"

type derpTestConn struct {
	net.Conn
	reply  bytes.Reader
	closed atomic.Bool
}

func (c *derpTestConn) Read(p []byte) (int, error)  { return c.reply.Read(p) }
func (c *derpTestConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *derpTestConn) Close() error                { c.closed.Store(true); return nil }

func derpTestMap(nodes ...*tailcfg.DERPNode) tailcfg.DERPMapView {
	return (&tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{1: {Nodes: nodes}}}).View()
}

func testDERP(t *testing.T) *derpDialer {
	ctx, cancel := context.WithCancel(t.Context())
	d := newDERPDialer(&node{ctx: ctx, gate: newGate(), via: &via{}}, nil)
	t.Cleanup(func() { cancel(); d.gate.close() })
	d.direct = func(context.Context, string, string) (net.Conn, error) {
		c := new(derpTestConn)
		c.reply.Reset([]byte("x"))
		return c, nil
	}
	d.proxy = func(context.Context, string, string) (net.Conn, error) { return new(derpTestConn), nil }
	d.set(derpTestMap(&tailcfg.DERPNode{HostName: "Relay.Test."}))
	return d
}

func dialDERP(t *testing.T, d *derpDialer, network, addr string, direct bool) net.Conn {
	t.Helper()
	c, err := d.dial(t.Context(), network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, ok := c.(*derpDirectConn); ok != direct {
		t.Fatalf("%s %s: got %T, want direct=%v", network, addr, c, direct)
	}
	return c
}

func TestDERPMapRoutesOnlyNodeDials(t *testing.T) {
	d := testDERP(t)
	d.set(derpTestMap(
		&tailcfg.DERPNode{HostName: "Relay.Test."},
		&tailcfg.DERPNode{HostName: "self.test", IPv4: "192.0.2.7", IPv6: "2001:db8::7", DERPPort: 8443},
		&tailcfg.DERPNode{HostName: "stun.test", STUNOnly: true},
	))
	dialDERP(t, d, "tcp4", derpTestAddr, true)
	dialDERP(t, d, "tcp6", "RELAY.TEST.:443", true)
	dialDERP(t, d, "tcp4", "192.0.2.7:8443", true)
	dialDERP(t, d, "tcp6", "[2001:db8:0::7]:8443", true)
	dialDERP(t, d, "tcp4", "192.0.2.7:443", false)
	dialDERP(t, d, "tcp4", "stun.test:443", false)
	dialDERP(t, d, "tcp", "control.test:443", false)
	dialDERP(t, d, "tcp", derpTestAddr, false)
	d.set(tailcfg.DERPMapView{})
	dialDERP(t, d, "tcp4", derpTestAddr, false)
}

func TestDERPMapArrivesDuringOrAfterProxyDial(t *testing.T) {
	d := testDERP(t)
	m := derpTestMap(&tailcfg.DERPNode{HostName: "early.test"})
	early := dialDERP(t, d, "tcp4", "early.test:443", false).(*derpProxyConn).Conn.(*derpTestConn)
	control := dialDERP(t, d, "tcp", "early.test:443", false).(*derpTestConn)
	d.set(m)
	if !early.closed.Load() || control.closed.Load() {
		t.Fatal("expected only the early DERP connection to close")
	}
	d.set(tailcfg.DERPMapView{})
	inFlight := new(derpTestConn)
	d.proxy = func(context.Context, string, string) (net.Conn, error) { d.set(m); return inFlight, nil }
	dialDERP(t, d, "tcp4", "early.test:443", true)
	if !inFlight.closed.Load() {
		t.Fatal("obsolete proxy connection stayed open")
	}
}

func TestDERPHandshakeAndEarlyDrop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDERP(t)
		dial := func(direct bool) net.Conn { return dialDERP(t, d, "tcp4", derpTestAddr, direct) }
		dial(true).Close()
		c := dial(true)
		c.Write([]byte("hello"))
		c.Close()
		dial(false).Close()
		dialDERP(t, d, "tcp6", derpTestAddr, true).Close()
		d.set(derpTestMap(&tailcfg.DERPNode{HostName: "relay.test"}))
		dial(false).Close()
		time.Sleep(time.Minute)
		c = dial(true)
		c.Write([]byte("hello"))
		buf := make([]byte, 1)
		c.Read(buf)
		c.Read(buf)
		c.Close()
		time.Sleep(time.Minute)
		dial(false).Close()
		time.Sleep(time.Minute)
		c = dial(true)
		c.Write([]byte("hello"))
		c.Read(buf)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if c.(*derpDirectConn).route.delay != 0 {
			t.Fatal("healthy connection retained its old backoff")
		}
		c.Read(buf)
		c.Close()
		c = dial(true)
		c.Write([]byte("hello"))
		c.Close()
		time.Sleep(time.Minute)
		dial(true).Close()
	})
}

func TestDERPEarlyCloseAfterReadBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDERP(t)
		c := dialDERP(t, d, "tcp4", derpTestAddr, true)
		c.Write([]byte("clienthello"))
		buf := make([]byte, 1)
		if _, err := c.Read(buf); err != nil {
			t.Fatalf("read alert bytes: %v", err)
		}
		c.Close()
		dialDERP(t, d, "tcp4", derpTestAddr, false).Close()
	})
}

func TestDERPLinkChangeDiscardsOldFailures(t *testing.T) {
	d := testDERP(t)
	old := dialDERP(t, d, "tcp4", derpTestAddr, true)
	old.Write([]byte("hello"))
	c := dialDERP(t, d, "tcp4", derpTestAddr, true)
	c.Write([]byte("hello"))
	c.Close()
	dialDERP(t, d, "tcp4", derpTestAddr, false).Close()
	d.linkChanged()
	old.Close()
	dialDERP(t, d, "tcp4", derpTestAddr, true)
}

func TestDERPCancellationAndFamilyRace(t *testing.T) {
	d := testDERP(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	good := d.direct
	d.direct = func(ctx context.Context, _, _ string) (net.Conn, error) { cancel(); return nil, ctx.Err() }
	if _, err := d.dial(ctx, "tcp4", derpTestAddr); !errors.Is(err, context.Canceled) {
		t.Fatalf("dial: %v", err)
	}
	d.direct = good
	dialDERP(t, d, "tcp4", derpTestAddr, true)
	d.direct = func(context.Context, string, string) (net.Conn, error) { return nil, net.ErrClosed }
	for range 2 {
		if _, err := d.dial(t.Context(), "tcp6", derpTestAddr); err == nil {
			t.Fatal("dual-stack tcp6 fell back beside tcp4")
		}
	}
	d.set(derpTestMap(&tailcfg.DERPNode{HostName: "relay.test", IPv4: "none"}))
	dialDERP(t, d, "tcp6", derpTestAddr, false)
}

func TestDERPTimeoutPreservesProxyBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDERP(t)
		d.direct = func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		c, err := d.dial(ctx, "tcp4", derpTestAddr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if elapsed := time.Since(start); elapsed != 750*time.Millisecond {
			t.Fatalf("direct used %v", elapsed)
		}
	})
}

func derpTestTLS(t *testing.T) (*tls.Config, string) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"relay.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}}, fmt.Sprintf("sha256-raw:%x", sha256.Sum256(der))
}

func TestDERPRecoveryRequiresTLS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDERP(t)
		server, cert := derpTestTLS(t)
		d.set(derpTestMap(&tailcfg.DERPNode{HostName: "relay.test", CertName: cert}))
		var calls atomic.Int32
		d.direct = func(ctx context.Context, _, _ string) (net.Conn, error) {
			switch calls.Add(1) {
			case 1:
				return nil, net.ErrClosed
			case 2:
				c, p := net.Pipe()
				p.Close()
				return c, nil
			case 3:
				c, p := net.Pipe()
				go func() { defer p.Close(); tls.Server(p, server).Handshake() }()
				return c, nil
			default:
				return new(derpTestConn), nil
			}
		}
		proxy := dialDERP(t, d, "tcp4", derpTestAddr, false).(*derpProxyConn).Conn.(*derpTestConn)
		time.Sleep(time.Minute)
		synctest.Wait()
		if calls.Load() != 2 || proxy.closed.Load() {
			t.Fatal("TCP alone removed the proxy")
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if calls.Load() != 3 || !proxy.closed.Load() {
			t.Fatalf("TLS recovery: calls=%d closed=%v", calls.Load(), proxy.closed.Load())
		}
		dialDERP(t, d, "tcp4", derpTestAddr, true)
	})
}

func TestDERPProbeStopsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDERP(t)
		var calls atomic.Int32
		d.direct = func(ctx context.Context, _, _ string) (net.Conn, error) {
			if calls.Add(1) > 1 {
				<-ctx.Done()
			}
			return nil, net.ErrClosed
		}
		c := dialDERP(t, d, "tcp4", derpTestAddr, false)
		time.Sleep(time.Minute)
		synctest.Wait()
		c.Close()
		synctest.Wait()
		time.Sleep(time.Hour)
		if calls.Load() != 2 {
			t.Fatalf("direct attempts=%d", calls.Load())
		}
	})
}

func TestDERPProbeTimeoutAndNodeStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDERP(t)
		ctx, stop := context.WithCancel(d.ctx)
		defer stop()
		d.ctx = ctx
		var calls atomic.Int32
		d.direct = func(ctx context.Context, _, _ string) (net.Conn, error) {
			if calls.Add(1) > 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, net.ErrClosed
		}
		proxy := dialDERP(t, d, "tcp4", derpTestAddr, false).(*derpProxyConn).Conn.(*derpTestConn)
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if calls.Load() != 2 || proxy.closed.Load() {
			t.Fatal("slow probe removed proxy")
		}
		d.linkChanged()
		time.Sleep(29 * time.Second)
		synctest.Wait()
		stop()
		d.gate.close()
		time.Sleep(time.Hour)
		if calls.Load() != 3 {
			t.Fatalf("node stop: direct attempts=%d", calls.Load())
		}
	})
}
