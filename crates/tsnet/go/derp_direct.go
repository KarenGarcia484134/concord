package main

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/metacubex/tailscale/net/netx"
	"github.com/metacubex/tailscale/net/tlsdial"
	"github.com/metacubex/tailscale/tailcfg"
	"github.com/metacubex/tailscale/util/eventbus"
	"github.com/metacubex/tls"
)

type derpDialer struct {
	ctx           context.Context
	gate          *gate
	direct, proxy netx.DialFunc
	roots         *x509.CertPool

	mu      sync.Mutex
	paths   map[derpPath]*derpRoute
	pending map[*derpProxyConn]derpPath
}

type derpPath struct{ network, address string }

type derpTarget struct {
	name, cert string
	hasIPv4    bool
}

type derpRoute struct {
	derpTarget
	mu    sync.Mutex
	delay time.Duration
	until time.Time
}

func newDERPDialer(n *node, roots *x509.CertPool) *derpDialer {
	return &derpDialer{
		ctx: n.ctx, gate: n.gate, direct: n.dial, proxy: n.via.dial, roots: roots,
		pending: make(map[*derpProxyConn]derpPath),
	}
}

func (n *node) watchDERP() {
	client := n.server.Sys().Bus.Get().Client("concord-derp")
	sub := eventbus.Subscribe[tailcfg.DERPMapView](client)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer client.Close()
		var last tailcfg.DERPMapView
		if lc, err := n.server.LocalClient(); err == nil {
			ctx, cancel := context.WithTimeout(n.ctx, 5*time.Second)
			m, _ := lc.CurrentDERPMap(ctx)
			cancel()
			last = m.View()
			n.derp.set(last)
		}
		for {
			select {
			case <-n.ctx.Done():
				return
			case <-sub.Done():
				return
			case m := <-sub.Events():
				if m != last {
					n.derp.set(m)
					last = m
				}
			}
		}
	}()
}

func derpHost(s string) string {
	s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.String()
	}
	return s
}

func derpTargets(m tailcfg.DERPMapView) map[derpPath]derpTarget {
	paths := make(map[derpPath]derpTarget)
	if !m.Valid() {
		return paths
	}
	for _, region := range m.Regions().All() {
		if !region.Valid() {
			continue
		}
		for _, node := range region.Nodes().All() {
			if !node.Valid() || node.STUNOnly() {
				continue
			}
			port := node.DERPPort()
			if port == 0 {
				port = 443
			}
			target := derpTarget{name: derpHost(node.HostName()), cert: node.CertName()}
			// Match derphttp.dialNode: empty means DNS, "none" disables a family.
			for _, dst := range [...]derpPath{{"tcp4", node.IPv4()}, {"tcp6", node.IPv6()}} {
				host := derpHost(dst.address)
				if host == "" {
					host = target.name
				}
				ip, err := netip.ParseAddr(host)
				if host == "" || (dst.address != "" && err != nil) || (ip.IsValid() && ip.Is4() != (dst.network == "tcp4")) {
					continue
				}
				if dst.network == "tcp4" {
					target.hasIPv4 = true
				}
				dst.address = net.JoinHostPort(host, strconv.Itoa(port))
				paths[dst] = target
			}
		}
	}
	return paths
}

func (d *derpDialer) set(m tailcfg.DERPMapView) {
	targets := derpTargets(m)
	paths := make(map[derpPath]*derpRoute, len(targets))
	var stale []*derpProxyConn
	d.mu.Lock()
	for path, target := range targets {
		r := d.paths[path]
		if r == nil || r.derpTarget != target {
			r = &derpRoute{derpTarget: target}
		}
		paths[path] = r
	}
	d.paths = paths
	for conn, path := range d.pending {
		if paths[path] != nil {
			stale = append(stale, conn)
		}
	}
	d.mu.Unlock()
	// A cached home connection can predate our first map. Redial only that stream.
	for _, conn := range stale {
		conn.Close()
	}
}

func (d *derpDialer) linkChanged() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for path, r := range d.paths {
		d.paths[path] = &derpRoute{derpTarget: r.derpTarget}
	}
}

func (d *derpDialer) route(p derpPath) *derpRoute {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.paths[p]
}

func (r *derpRoute) ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !time.Now().Before(r.until)
}

func (r *derpRoute) failed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delay = min(15*time.Minute, max(time.Minute, r.delay*2))
	r.until = time.Now().Add(r.delay)
}

func (r *derpRoute) healthy() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delay, r.until = 0, time.Time{}
}

func (d *derpDialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	// derphttp races tcp4/tcp6; control uses tcp even when it shares a DERP endpoint.
	if network != "tcp4" && network != "tcp6" {
		return d.proxy(ctx, network, address)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	path := derpPath{network, net.JoinHostPort(derpHost(host), port)}
	r := d.route(path)
	if r == nil {
		conn, err := d.proxy(ctx, network, address)
		if err != nil {
			return nil, err
		}
		d.mu.Lock()
		r = d.paths[path]
		if r == nil {
			c := &derpProxyConn{Conn: conn}
			c.done = func() {
				d.mu.Lock()
				delete(d.pending, c)
				d.mu.Unlock()
			}
			d.pending[c] = path
			d.mu.Unlock()
			return c, nil
		}
		d.mu.Unlock()
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	var directErr error
	if r.ready() {
		try := ctx
		if deadline, ok := ctx.Deadline(); ok {
			var cancel context.CancelFunc
			try, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
			defer cancel()
		}
		conn, err := d.direct(try, network, address)
		if err == nil {
			c := &derpDirectConn{Conn: conn, ctx: d.ctx, route: r, opened: time.Now()}
			c.timer = time.AfterFunc(derpHealthyAfter, func() {
				if c.read.Load() && !c.failed.Load() && !c.closed.Load() {
					r.healthy()
				}
			})
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.failed()
		directErr = err
	}
	if network == "tcp6" && r.hasIPv4 {
		if directErr == nil {
			directErr = errors.New("DERP IPv6 path backing off")
		}
		return nil, directErr
	}
	conn, err := d.proxy(ctx, network, address)
	if err != nil {
		return nil, err
	}
	life, cancel := context.WithCancel(d.ctx)
	c := &derpProxyConn{Conn: conn, done: cancel}
	go d.retry(life, c, path)
	return c, nil
}

const derpHealthyAfter = 10 * time.Second

type derpDirectConn struct {
	net.Conn
	ctx                         context.Context
	route                       *derpRoute
	opened                      time.Time
	timer                       *time.Timer
	wrote, read, failed, closed atomic.Bool
}

func (c *derpDirectConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && !c.read.Load() {
		c.read.Store(true)
	}
	if err != nil {
		c.failed.Store(true)
	}
	return n, err
}

func (c *derpDirectConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if len(p) > 0 && !c.wrote.Load() {
		c.wrote.Store(true)
	}
	if err != nil {
		c.failed.Store(true)
	}
	return n, err
}

func (c *derpDirectConn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	c.timer.Stop()
	if c.wrote.Load() {
		if time.Since(c.opened) < derpHealthyAfter {
			if c.ctx.Err() == nil {
				c.route.failed()
			}
		} else {
			c.route.healthy()
		}
	}
	return c.Conn.Close()
}

type derpProxyConn struct {
	net.Conn
	done func()
}

func (c *derpProxyConn) Close() error {
	c.done()
	return c.Conn.Close()
}

func (d *derpDialer) retry(ctx context.Context, c net.Conn, path derpPath) {
	if !d.gate.enter() {
		return
	}
	defer d.gate.leave()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		r := d.route(path)
		if r == nil {
			return
		}
		if !r.ready() {
			continue
		}
		err := d.probe(ctx, path, r.derpTarget)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.failed()
			continue
		}
		if d.route(path) == r {
			c.Close()
			return
		}
	}
}

func (d *derpDialer) probe(ctx context.Context, path derpPath, target derpTarget) error {
	dialCtx, cancel := context.WithTimeout(ctx, 650*time.Millisecond)
	conn, err := d.direct(dialCtx, path.network, path.address)
	cancel()
	if err != nil {
		return err
	}
	defer conn.Close()
	cfg := tlsdial.Config(nil, &tls.Config{RootCAs: d.roots, NextProtos: []string{"http/1.1"}})
	cfg.ServerName = target.name
	if hash, ok := strings.CutPrefix(target.cert, "sha256-raw:"); ok {
		tlsdial.SetConfigExpectedCertHash(cfg, hash)
	} else if target.cert != "" {
		tlsdial.SetConfigExpectedCert(cfg, target.cert)
	}
	tlsCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return tls.Client(conn, cfg).HandshakeContext(tlsCtx)
}
