// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"crypto/ed25519"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/internal/dht"
	"github.com/AFK-in-RL/tsubasa/mesh"
)

// How a node is found that has moved with nobody there to tell.
//
// A node says where it is to those it has a session with, and they pass it on. So while there is
// a machine that stays where its owner has said it is (mesh.Cert.At), and this one has a session
// with it, whoever moves is heard of there. Without one, two that have moved meanwhile have lost
// each other, and one that has just been given its line has nobody to call. Then each leaves word
// for the other in the table that BitTorrent's clients keep among them (dht, mesh.Whereabouts),
// and looks there for the other's: when it has missed it for a quarter as long again, as it asks
// (asknode.go), and no more seldom than every ten minutes. What it finds is one more place to ask
// at; and since both ask, each from its door, both their routers let the other in.
//
// A computer that comes back after hours leaves its word at once, and the one at home is to hear of it. The
// table has no doorbell: in between that one asks the few that would have the word (dht.Again), twice a minute.
//
// The table is asked from the door too: what it says of where that is seen is where the others
// are to come. While nobody is missed nothing is sent.

// Finder has a node look for the others so, and is what it has of the table from one run to the
// next: the nodes that answered. Keep is told them as they change. Names finds the addresses of
// those that are always there. Beside, if set, says whether what the door sends to anywhere goes
// beside the tunnel now: by the tunnel the table would see its exit.
type Finder struct {
	Known  []netip.AddrPort
	Keep   func([]netip.AddrPort)
	Names  func(ctx context.Context, host string) ([]netip.Addr, error)
	Beside func() bool
	// Seldom: it does not look in between, for a machine that is to be let sleep.
	Seldom bool

	open func(send func(to netip.AddrPort, b []byte), known []netip.AddrPort) table // tests
}

// table is a dht.Node.
type table interface {
	Put(ctx context.Context, key ed25519.PrivateKey, say func() (seq int64, v []byte)) (kept int, err error)
	Get(ctx context.Context, key ed25519.PublicKey) (v []byte, seq int64, err error)
	Again(ctx context.Context, key ed25519.PublicKey) (v []byte, seq int64, err error)
	Take(from netip.AddrPort, b []byte) bool
	Seen() []netip.AddrPort
	Known() []netip.AddrPort
}

// missed is a node that there is no way to.
type missed struct {
	since, next      time.Time
	again            time.Time // when those that would have its word are asked for it,
	near             bool      // if they are known
	mesh.Whereabouts           // as it was found last

	left  []mesh.Place // the word that was left for it, and until when it is good
	until time.Time
}

const (
	missedFor = 3 * time.Second // before it is looked for, if there is somebody to ask: that may answer yet
	lookLeast = 5 * time.Second
	lookMost  = 10 * time.Minute
	lookSoon  = 10 * time.Second // for one that was given a line in the last ten: somebody is about to start it, and waits
	lookAgain = 30 * time.Second // in between; or when it has been missed for a thousandth as long again
	wordFor   = 50 * time.Minute // the table forgets it after two hours, or sooner
	looksAt   = 3                // for so many at a time
)

// misses is the nodes to look for now, those to look for where their word would be, those to leave word for, and
// when that is to be asked again; the zero time if none is missed (mu). It goes by the clock, for a machine that sleeps has no other
// that goes on; what is further off than it can be was said by a clock that has been put right.
func (x *Mesh) misses(now time.Time) (look, again, leave []mesh.ID, next time.Time) {
	now = now.Round(0)
	meets := func(id mesh.ID) bool { return len(x.m.Node(id).Cert.At) > 0 } // whoever moves is heard of there
	there := x.leaving || x.out || x.m.Late(now) || len(x.near) > 0 && meets(x.m.Self())
	may := slices.ContainsFunc(x.m.Nodes(), func(n mesh.Node) bool { return meets(n.ID) }) // there may be one yet
	for id := range x.near {
		there = there || meets(id)
	}
	gone := map[mesh.ID]bool{}
	if !there {
		for id := range x.dials {
			gone[id] = x.near[id] == nil
		}
		for _, i := range x.m.Invitations(now) { // who comes by it is to be found by the one that it calls
			gone[i.ID] = x.near[i.ID] == nil && (i.Cert.By == x.m.Self() || i.Cert.By == mesh.ID{} || i.Cert.Guest() && x.m.Deal(x.m.Self(), i.ID))
		}
		for id := range gone {
			for other := range x.near { // or else it is told by that one
				if _, ok := x.m.Way(other, id); ok {
					gone[id] = false
				}
			}
		}
	}
	for id := range x.missed {
		if !gone[id] {
			delete(x.missed, id)
		}
	}
	for id, is := range gone {
		if !is {
			continue
		}
		m := x.missed[id]
		if m == nil {
			m = &missed{since: now, next: now}
			if x.missed[id] = m; may || len(x.meet(id)) > 0 {
				m.next = now.Add(missedFor)
			}
		}
		if m.next.Sub(now) > lookMost || m.again.Sub(now) > lookMost || m.until.Sub(now) > wordFor {
			m.since, m.next, m.again, m.until = now, now, now, now
		}
		between := m.near && !x.Find.Seldom
		due := !now.Before(m.next)
		if due || between && !now.Before(m.again) {
			m.again = now.Add(min(max(now.Sub(m.since)/1000, lookAgain), lookMost))
			if !due {
				again = append(again, id)
			}
		}
		if due {
			most := lookMost
			if x.m.Node(id).Cert.Can&mesh.Invited != 0 && now.Sub(m.since) < most {
				most = lookSoon
			}
			look, m.next = append(look, id), now.Add(min(max(now.Sub(m.since)/4, lookLeast), most))
		}
		if (due || !m.until.IsZero()) && (!now.Before(m.until) || !slices.Equal(m.left, x.place)) {
			leave, m.left, m.until = append(leave, id), slices.Clone(x.place), now.Add(wordFor)
		}
		at := m.next
		if !m.until.IsZero() && m.until.Before(at) {
			at = m.until
		}
		if between && m.again.Before(at) {
			at = m.again
		}
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return look, again, leave, next
}

// finds looks for the nodes that are missed, and leaves word for them, until ctx ends.
func (x *Mesh) finds(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var by netip.AddrPort // one of the table, wherever that is
	x.mu.Lock()
	moves, moved := x.moves.Load(), x.moved
	x.mu.Unlock()
	for ctx.Err() == nil {
		told := x.news.Next()
		x.mu.Lock()
		if m := x.moves.Load(); m != moves {
			if moves = m; x.moved != moved || x.alone { // this machine is somewhere else, or may have a network again
				moved = x.moved
				for _, m := range x.missed {
					now := time.Now().Round(0)
					m.since, m.next, m.until = now, now, now
				}
			}
		}
		look, again, leave, next := x.misses(time.Now())
		if len(look)+len(again)+len(leave) > 0 && x.Find.Beside != nil && !x.Find.Beside() {
			look, again, leave, x.alone = nil, nil, nil, true
		}
		x.says(x.losses(time.Now()))
		x.mu.Unlock()
		if len(look)+len(again)+len(leave) > 0 {
			t := x.opensTable(ctx)
			if k := t.Known(); !by.IsValid() && len(k) > 0 {
				by = k[0]
			}
			if by.IsValid() { // the door stands open for all: to look for the way out to each would make a route for it
				_ = x.aim(by)
			}
			var all sync.WaitGroup
			var alone atomic.Bool // nobody in it answers
			turn := make(chan struct{}, looksAt)
			each := func(ids []mesh.ID, do func(context.Context, table, mesh.ID) error) {
				for _, id := range ids {
					all.Go(func() {
						turn <- struct{}{}
						defer func() { <-turn }()
						if errors.Is(do(ctx, t, id), dht.ErrAlone) {
							alone.Store(true)
						}
					})
				}
			}
			each(look, func(ctx context.Context, t table, id mesh.ID) error { return x.looks(ctx, id, t.Get) })
			each(again, func(ctx context.Context, t table, id mesh.ID) error { return x.looksAgain(ctx, id, t) })
			each(leave, x.leaves)
			all.Wait()
			x.mu.Lock()
			x.sees(t)
			x.alone = alone.Load()
			x.mu.Unlock()
			if x.Find.Known = t.Known(); x.Find.Keep != nil && len(look)+len(leave) > 0 {
				x.Find.Keep(x.Find.Known)
			}
			if alone.Load() {
				x.table.Store(nil) // there may have been no network to find the first of its nodes by
			}
			continue // that took a while
		}
		timer.Stop()
		if !next.IsZero() {
			timer.Reset(time.Until(next))
		}
		select {
		case <-ctx.Done():
		case <-told:
		case <-timer.C:
		}
	}
}

// sees takes where the table sees this node's door (mu), if most of those that answered say the same address: some
// lie. Of a router that moves it, it takes one of the ports, and stays with that.
func (x *Mesh) sees(t table) {
	all := t.Seen()
	at, says, port := agreed(all)
	most := func(n int) bool { return n > 2 && 2*n > len(all) }
	is := mesh.Place{Addr: at, Seen: true, Moves: !most(port)}
	if !most(says) || is == x.seenAt || is.Moves && x.seenAt.Moves && at.Addr() == x.seenAt.Addr.Addr() {
		return
	}
	x.seenAt = is
	x.reach(time.Now())
}

// Lost is why a node that is looked for is not had, as far as this one can tell.
type Lost string

const (
	LostNet     Lost = "network" // nobody in the table answers: this machine has no internet, or one without UDP
	LostOther   Lost = "other"   // the other one says nothing. It does not run, it seems
	LostRouters Lost = "routers" // one's router moves its door, so that they cannot meet over IPv4, and not both have IPv6
	lostAfter        = 15 * time.Second
)

// losses is that of all it looks for (mu).
func (x *Mesh) losses(now time.Time) map[mesh.ID]Lost {
	all := map[mesh.ID]Lost{}
	six := func(p mesh.Place) bool { return p.Addr.Addr().Is6() }
	moves := func(p mesh.Place) bool { return p.Moves }
	for id, m := range x.missed {
		switch {
		case now.Sub(m.since) < lostAfter:
		case x.alone:
			all[id] = LostNet
		case (slices.ContainsFunc(x.place, moves) || slices.ContainsFunc(m.At, moves)) && !(slices.ContainsFunc(x.place, six) && slices.ContainsFunc(m.At, six)) && len(m.At) > 0:
			all[id] = LostRouters
		default:
			all[id] = LostOther
		}
	}
	return all
}

// says has it be known why nodes are not had, if that is another than it was (mu).
func (x *Mesh) says(why map[mesh.ID]Lost) {
	if maps.Equal(why, x.lost) {
		return
	}
	for id, w := range why {
		if w == LostRouters && x.lost[id] != w {
			x.cfg.notef("node %v is found, and its router or this one's lets the two not meet: with IPv6 at both, or a server in the network, they do", id)
		}
	}
	x.lost = why
	x.news.Tell()
}

// looksAgain looks for a node where its word would be, and, if those that have it are there no more, everywhere.
func (x *Mesh) looksAgain(ctx context.Context, id mesh.ID, t table) error {
	if err := x.looks(ctx, id, t.Again); !errors.Is(err, dht.ErrAlone) {
		return err
	}
	return x.looks(ctx, id, t.Get)
}

// looks looks for a node by get.
func (x *Mesh) looks(ctx context.Context, id mesh.ID, get func(context.Context, ed25519.PublicKey) ([]byte, int64, error)) (err error) {
	defer func() {
		x.mu.Lock()
		if m := x.missed[id]; m != nil {
			m.near = !errors.Is(err, dht.ErrAlone)
		}
		x.mu.Unlock()
	}()
	x.mu.Lock()
	spots := x.m.Spots(id, time.Now())
	x.mu.Unlock()
	for _, key := range spots {
		b, _, err := get(ctx, key)
		x.cfg.logf("node %v is looked for in the table: %d bytes, %v", id, len(b), err)
		if err == dht.ErrNone {
			continue
		} else if err != nil {
			return err
		}
		x.mu.Lock()
		w, err := x.m.Found(id, b, time.Now())
		if m := x.missed[id]; err == nil && m != nil && w.When.After(m.When) {
			m.Whereabouts = w
			x.plan() // it may be one that is called now,
			if d := x.dials[id]; d != nil {
				d.until = time.Now() // and is by both at once, or neither's router lets the other in
			}
			x.news.Tell()
		}
		x.mu.Unlock()
		if err == nil {
			break
		}
	}
	return nil
}

// leaves leaves word for a node of where this one is.
func (x *Mesh) leaves(ctx context.Context, t table, id mesh.ID) error {
	x.mu.Lock()
	key, _ := x.m.Leave(id, nil, time.Now())
	x.mu.Unlock()
	if key == nil {
		return nil
	}
	kept, err := t.Put(ctx, key, func() (int64, []byte) {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.sees(t)
		m, now := x.missed[id], time.Now()
		if m == nil || len(x.place) == 0 {
			return 0, nil
		}
		m.left = slices.Clone(x.place)
		_, word := x.m.Leave(id, m.left, now)
		return now.UnixMilli(), word
	})
	x.cfg.logf("node %v is left word of where this one is: %d have it, %v", id, kept, err)
	if err != nil && ctx.Err() == nil {
		x.mu.Lock()
		if m := x.missed[id]; m != nil {
			m.until = m.next
		}
		x.mu.Unlock()
	}
	return err
}

// opensTable is the table, asked from now on.
func (x *Mesh) opensTable(ctx context.Context) table {
	if t := x.table.Load(); t != nil {
		return *t
	}
	open := x.Find.open
	known := slices.Clone(x.Find.Known)
	if open == nil {
		open = func(send func(netip.AddrPort, []byte), known []netip.AddrPort) table { return dht.New(send, known) }
		within, cancel := context.WithTimeout(ctx, 5*time.Second)
		at := make([][]netip.AddrPort, len(dht.Entries))
		var all sync.WaitGroup
		for i, e := range dht.Entries {
			all.Go(func() {
				host, p, _ := net.SplitHostPort(e)
				port, _ := strconv.ParseUint(p, 10, 16)
				ips, _ := x.Find.Names(within, host) // without any, those of the last run will do
				for _, ip := range ips {
					at[i] = append(at[i], netip.AddrPortFrom(ip.Unmap(), uint16(port)))
				}
			})
		}
		all.Wait()
		cancel()
		for _, a := range slices.Concat(at...) {
			if !slices.Contains(known, a) {
				known = append(known, a)
			}
		}
	}
	t := open(func(to netip.AddrPort, b []byte) { _, _ = x.server.conn.WriteToUDP(b, net.UDPAddrFromAddrPort(to)) }, known)
	x.table.Store(&t)
	return t
}

// foundAt is where a node that is missed was found (mu).
func (x *Mesh) foundAt(id mesh.ID) []mesh.Place {
	if m := x.missed[id]; m != nil {
		return m.At
	}
	return nil
}

// tookFromTable takes a datagram that came to the door from the table.
func (x *Mesh) tookFromTable(pkt []byte, from netip.AddrPort) bool {
	t := x.table.Load()
	return t != nil && len(pkt) > 0 && pkt[0] == 'd' && (*t).Take(netip.AddrPortFrom(from.Addr().Unmap(), from.Port()), pkt)
}
