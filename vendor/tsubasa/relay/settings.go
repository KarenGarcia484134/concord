// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"errors"
	"net"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/calib"
	"github.com/AFK-in-RL/tsubasa/internal/obfs"
	"github.com/AFK-in-RL/tsubasa/link"
)

// settings are what a client goes by. They are of its session, and change with that alone (Take).
type settings struct {
	Config
	keepalive time.Duration
	obf       *obfs.Obfuscator // the outer obfuscation's, where its prefix is tuned (Autotune): the same from session to session
}

// newClient is a client of servers, which are its own to keep.
func newClient(app PacketIO, servers []*net.UDPAddr, cfg Config, keepalive time.Duration) *Client {
	c := &Client{app: app, servers: servers, silence: make(chan *link.Link, 1)}
	c.set.Store(&settings{Config: cfg, keepalive: keepalive, obf: cfg.newObf()})
	return c
}

// cfg is what the client goes by now.
func (c *Client) cfg() *settings {
	if s := c.set.Load(); s != nil {
		return s
	}
	return new(settings)
}

// goingBy is cfg with what is the client's own in it.
func (c *Client) goingBy(cfg Config, keepalive time.Duration) *settings {
	cfg.gone, cfg.back, cfg.joins = c.lost, c.awake.Tell, &c.joins
	if cfg.Hellos == nil {
		cfg.Hellos = new(Hellos)
	}
	if cfg.Sites == nil {
		cfg.Sites = new(Sites)
	}
	return &settings{Config: cfg, keepalive: keepalive, obf: cfg.newObf()}
}

// Take has a client that runs go by cfg. It makes a session by that, and leaves the one it has, as
// when it hops: what is open goes on. With no answer it goes on by what it had, and says so. One
// without a session yet asks for its first by cfg.
//
// The servers, their key and the application's side are the client's for good, and one of a chain
// or a network takes nothing (errors.ErrUnsupported).
func (c *Client) Take(cfg Config, keepalive time.Duration) error {
	c.hsMu.Lock()
	defer c.hsMu.Unlock()
	was := c.cfg()
	switch {
	case c.shut:
		return net.ErrClosed
	case c.chain != nil || was.carry != nil || was.further != nil || !bytes.Equal(cfg.PSK, was.PSK):
		return errors.ErrUnsupported
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	s := c.goingBy(cfg, keepalive)
	c.mu.Lock()
	idx, l, began := c.serverIdx, c.link, c.began
	c.mu.Unlock()
	if l == nil {
		c.set.Store(s)
		c.changed.Tell()
		return nil
	}
	// Where the server was said to be, and where the session is if that is elsewhere.
	d := c.dialPlace(s, idx, nil, c.servers[idx], 0, 0)
	if d.err != nil && began.IsValid() && began != placeAt(c.servers[idx]) {
		d = c.dialPlace(s, idx, nil, net.UDPAddrFromAddrPort(began), 0, 0)
	}
	if d.err != nil {
		return d.err
	}
	c.install(d)
	return nil
}

// goBy runs what goes by the settings s alone, until they are others.
func (c *Client) goBy(s *settings) {
	if c.over != nil {
		c.over()
	}
	ctx, over := context.WithCancel(c.ctx)
	c.over = over
	var cal *calib.Calibrator
	if s.Calibrate {
		cs := s.Calib
		if cs.MaxWire <= 0 {
			if l := c.currentLink(); l != nil && !s.lookQUIC() { // it is what the server sends that is looked at
				cs.MaxWire = l.Params().MaxWire
			} else {
				cs.MaxWire = s.linkConfig().MaxWire
			}
		}
		if cs.Logger == nil {
			cs.Logger = s.Logger
		}
		cs.Watched = func() bool {
			l := c.currentLink()
			return l != nil && l.Has(crypto.Cap312)
		}
		cal = calib.New(cs, c.sendProbeReq, c.applyCalibration)
		c.run(func() { cal.Run(ctx) })
	}
	c.cal.Store(cal)
	if s.Transport == "auto" {
		c.run(func() { c.underTCPLoop(ctx) })
	}
	if s.keepalive > 0 {
		c.run(func() { c.keepaliveLoop(ctx) })
	}
	if every := s.hop(); every > 0 {
		c.run(func() { c.hopLoop(ctx, every) })
	}
	c.run(func() { c.watchLoop(ctx, s) })
	if s.Autotune > 0 {
		c.run(func() { c.autotuneLoop(ctx, s) })
	}
}
