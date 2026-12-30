// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"time"

	"github.com/AFK-in-RL/tsubasa/link"
)

// A client with transport=auto has one path of its session under TCP headers
// (fake-TCP) where that does better, beside the UDP paths it has anyway. The
// path stands apart from them (link.Apart): it carries the traffic by itself
// while the judge (autoWire) says so, and at once when no UDP path answers.
// Both ways go by the client's judgement, which it tells the server with the
// number of its paths (link.CarryAlone). It is opened when first wanted and
// kept: UDP that serves never has one beside it.

// underTCP notes on the server that a path comes under TCP headers. The one that
// does stands apart, until the client says otherwise. Where several do the session
// is of that kind (transport=faketcp) and none does: each stood apart as its packets
// came, and with it changed, a hundred times a second, which paths there were to
// send on and what was given up as lost on the others.
func (ss *serverSession) underTCP(path uint8) {
	on := uint32(1) << path
	if ss.tcp.Load()&on != 0 {
		return
	}
	if ss.tcp.Or(on) == 0 {
		ss.link.Apart(path, false)
	} else {
		ss.link.NoneApart()
	}
}

// underTCPLoop steps the judge with what the session has delivered and carries
// out what it says: once a tick while something crosses or is on trial, and at
// once when a wire stops answering or answers again. (For fake-TCP to be had the
// server must listen for it too, on the same wire: JoinFakeTCP.)
func (c *Client) underTCPLoop(ctx context.Context) {
	var aw *autoWire
	var of *link.Link
	var last time.Time // the last tick
	asleep := false
	for {
		changed := c.changed.Next()
		c.mu.Lock()
		l, tun, first := c.link, c.tun, c.underTCP
		c.mu.Unlock()
		var news <-chan struct{}
		var tick <-chan time.Time
		if l != nil {
			mw, ok := tun.(*multiWire)
			if !ok {
				return // a carried session: the chain's hops see to their wires
			}
			news = l.PathNews()
			now := time.Now()
			if l != of {
				of, aw, last, asleep = l, newAutoWire(), now, false
				l.Follow()
				if first { // made so because UDP did not answer
					aw.fake, aw.dead = true, true
					l.Apart(0, true)
					c.tellCarry(l, mw, link.CarryAlone, true)
				}
			}
			if asleep {
				aw.pause(now.Sub(last))
				last = now
			}
			in := c.autoLook(l, mw, aw)
			in.took = now.Sub(last)
			if in.took >= autoEvery || aw.phase == autoSteady && (in.silent || in.farther || aw.dead && in.back) {
				last = now
				c.underTCPStep(l, mw, aw, in)
			}
			if asleep = !l.Busy() && aw.phase == autoSteady && !in.silent; !asleep {
				tick = time.After(time.Until(last.Add(autoEvery)))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-news:
		case <-tick:
		}
	}
}

// autoLook is what the judge is told of the session.
func (c *Client) autoLook(l *link.Link, mw *multiWire, aw *autoWire) autoIn {
	// What the application was brought and what it gave: what a wire
	// is for, whatever it lost and repaired on the way. (What it gave
	// is not what arrived; an application gives what it sees arrive.)
	in := autoIn{streams: c.onStreams.Load()}
	if t := c.talk.Load(); t != nil {
		in.streams += t.carried.Load()
	}
	in.bytes = c.inPackets.Load() + in.streams
	udp, tcp := false, false // some path of each answers
	udpGone, tcpGone := false, false
	limps := true      // all of the one's flows are cut soon,
	past, most := 0, 0 // and how many a flow has carried that goes on there; the most that one of the other's has
	for _, p := range l.Paths() {
		of := 0
		if f := mw.stateOf(p.ID); f != nil {
			of = f.past()
		}
		if l.IsApart(p.ID) == aw.fake {
			limps, past = limps && of > 0, max(past, of)
		} else if of == 0 && !p.Dead {
			most = max(most, l.Carried(p.ID))
		}
		if l.IsApart(p.ID) {
			tcp, tcpGone = !p.Dead && p.Recv > 0, p.Dead
		} else {
			udp, udpGone = udp || !p.Dead && p.Known, udpGone || p.Dead
		}
		if p.Active {
			in.rtt = max(in.rtt, p.SRTT)
			// So much that one that lost nothing would be taken in its place.
			in.lossy = in.lossy || p.InKnown && link.LessLoss(0, p.InOn, p.LossIn, p.InOn) || p.Known && link.LessLoss(0, p.On, p.Loss, p.On)
		}
	}
	in.limps = limps && past > 0
	in.farther = in.limps && most >= past
	if in.silent, in.probeUp = udpGone && !udp, tcp; aw.fake {
		in.silent, in.back = tcpGone, udp
	}
	return in
}

func (c *Client) underTCPStep(l *link.Link, mw *multiWire, aw *autoWire, in autoIn) {
	name := map[bool]string{false: "UDP", true: "fake-TCP"}
	was, phase := aw.fake, aw.phase
	switch act := aw.step(in); act {
	case actStartProbe:
		why := "a transfer takes all that UDP gives"
		if in.silent {
			why = "UDP answers nothing"
		} else if in.lossy {
			why = "UDP loses"
		}
		c.cfg().logf("transport auto: %s: seeing whether fake-TCP gets through", why)
		if !in.probeUp {
			say := c.cfg().notef // what was asked for is not to be had
			if in.silent || c.cfg().further != nil {
				say = c.cfg().logf // nothing is, or it is a node, and many of those listen for none
			}
			go c.openUnderTCP(l, mw, say)
		}
	case actToFakeTCP, actToUDP:
		switch {
		case phase == autoTrial && aw.phase == autoConfirm:
			c.cfg().logf("transport auto: %s delivered more than %s had: back on %s for a moment, to see it deliver less again", name[was], name[!was], name[!was])
		case phase == autoTrial:
			c.cfg().logf("transport auto: %s delivered no more than %s: back on %s", name[was], name[!was], name[!was])
		case phase == autoConfirm:
			c.cfg().notef("transport auto: %s delivers more than %s: the traffic goes on it", name[!was], name[was])
		case aw.phase == autoTrial:
			c.cfg().logf("transport auto: on %s for a while, to see what it delivers", name[!was])
		case in.farther:
			c.cfg().notef("transport auto: flows over %s are cut after a few datagrams, and over %s they are not: the traffic goes on that", name[was], name[!was])
		case in.back && !in.silent:
			c.cfg().notef("transport auto: UDP answers again: the traffic goes on it")
		default:
			c.cfg().notef("transport auto: %s answers nothing: the traffic goes on %s", name[was], name[!was])
		}
		l.Alone(act == actToFakeTCP)
		if path, ok := l.ApartPath(); ok {
			if f := mw.stateOf(path); f != nil {
				f.mu.Lock()
				f.lends()
				f.mu.Unlock()
			}
		}
		c.tellCarry(l, mw, link.CarryAlone, act == actToFakeTCP)
	case actNone:
		if phase == autoConfirm && aw.phase == autoSteady {
			c.cfg().logf("transport auto: %s delivers as much now as %s did: it was the traffic, and it stays on %s", name[was], name[!was], name[was])
		}
	}
}

// openUnderTCP gives the session its path under TCP headers, or that path a
// flow anew where it has one that died.
func (c *Client) openUnderTCP(l *link.Link, mw *multiWire, say func(string, ...any)) {
	to := c.tcpAddr(c.currentServer())
	if to == nil {
		return
	}
	path, ok := l.ApartPath()
	if ok {
		l.PathAnew(path)
	} else if path, ok = l.SparePath(); !ok {
		return
	}
	l.Apart(path, false)
	c.size(l, mw, true)
	why := ""
	if err := c.drawFlow(l, mw, path, placeAt(to), c.cfg().on(true)); err != nil {
		l.NoneApart() // the next to have its number may be a flow over UDP
		why = err.Error()
	}
	// It is tried again and again, for a driver may have been put there meanwhile, and said once.
	if c.noTCP.Swap(why) != why && why != "" {
		say("transport auto: %s", why)
	}
}
