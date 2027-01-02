// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"slices"
	"time"

	"github.com/AFK-in-RL/tsubasa/internal/frame"
)

// A flow that a network cuts short can be made one that it does not cut: the flow is opened by the server, not
// by this end. The server sends a datagram from its port to this end at the port the flow is to open from, and
// the network takes the flow for one that began outside. So this end asks first (frame.FieldKnock): WantKnock
// says which flow, the server knocks it and names the knock back (frame.FieldKnocked), and AwaitKnock says that
// the knock has gone, which is when the flow's first datagram may go. A flow that is given up is taken off the
// ask. Each is a declaration, so it is said again until the other end has named it.

// WantKnock asks the server to knock a flow from port to the server's port s, and returns the knock that
// AwaitKnock waits for. One ask is a beat of frame.KnockMax of them, the first first: the others have theirs a round trip later.
func (l *Link) WantKnock(port, s uint16) frame.Knock {
	c := &l.ctl
	c.mu.Lock()
	defer c.mu.Unlock()
	c.knockNext++
	k := frame.Knock{Port: port, Server: s, Nonce: c.knockNext}
	c.knockWant = append(c.knockWant, k)
	l.declareWant()
	return k
}

// declareWant says what is asked now. Caller holds c.mu.
func (l *Link) declareWant() {
	by := time.Now().Add(rideFor)
	if l.ctl.declare(frame.FieldKnock, frame.AppendKnocks(nil, l.ctl.knockWant), by) {
		l.By(by)
	}
}

// AwaitKnock waits up to d for the server to name the knock k, and says whether it did. A knock the server refuses (it
// has no socket on the port: the naming has server port 0) is not waited for: the wait ends at once, and the port is
// marked (KnockRefused). Either way k is no longer asked for, so that the server forgets it too.
func (l *Link) AwaitKnock(k frame.Knock, d time.Duration) bool {
	c := &l.ctl
	timeout := time.NewTimer(d)
	defer timeout.Stop()
	refusal := frame.Knock{Port: k.Port, Nonce: k.Nonce}
	for {
		news := c.knockNews.Next() // taken before what is looked at, so that a naming in the meantime is not missed
		c.mu.Lock()
		named := slices.Contains(c.knockGot, k)
		refused := !named && slices.Contains(c.knockGot, refusal)
		if refused {
			if c.knockRefused == nil {
				c.knockRefused = map[uint16]bool{}
			}
			c.knockRefused[k.Server] = true
		}
		c.mu.Unlock()
		if named || refused {
			l.forget(k)
			return named
		}
		select {
		case <-news:
		case <-timeout.C:
			l.forget(k)
			return false
		}
	}
}

// forget takes k off the ask.
func (l *Link) forget(k frame.Knock) {
	c := &l.ctl
	c.mu.Lock()
	defer c.mu.Unlock()
	c.knockWant = slices.DeleteFunc(c.knockWant, func(w frame.Knock) bool { return w == k })
	l.declareWant()
}

// SayKnocked names to the client the knocks this end has sent for what it asked (frame.FieldKnocked).
func (l *Link) SayKnocked(ks []frame.Knock) bool {
	return l.declare(frame.FieldKnocked, frame.AppendKnocks(nil, ks))
}

// KnockRefused says whether the server has refused knocks from its port s on this link: it has no socket there, so no
// knock can come from it, and a flow to that port is not knocked.
func (l *Link) KnockRefused(s uint16) bool {
	c := &l.ctl
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.knockRefused[s]
}
