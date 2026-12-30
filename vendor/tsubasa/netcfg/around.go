// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"context"
	"log"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// Whoever hands out a network's addresses can hand out routes with them, and one that is narrower
// than the tunnel's has what it covers go by that network in the clear, with nothing to show for
// it (TunnelVision, CVE-2024-3661). around has it go into the tunnel all the same, by two routes of half that
// size, as the default route's is; one for a single address, which has no halves, is taken out
// until the end. What this run has go outside does so by such a route, if there is one: that is how
// a server is reached by the second of two lines.
//
// The system says of each route that comes which it is, and that is enough to tell those that lead around the
// tunnel from this run's own, by the thousand as those are: the table is read for one of the former alone.
type around struct {
	t     *routeTable
	mu    sync.Mutex
	ours  map[netip.Prefix]bool // this run's, and whether they lead into the tunnel
	left  map[netip.Prefix]int  // what is to go outside, by whoever's route, and how many of said say so
	said  map[any][]netip.Prefix
	gone  map[netip.Prefix]bool // those that went while the table was being read; nil: it is not
	halve []routeSpec           // those of them that are here for others'
	out   []routeSpec           // others' that were taken out
	waits bool                  // there is one by an interface that has no default route yet
	news  chan struct{}
	stop  context.CancelFunc
	done  chan struct{}
}

func newAround(t *routeTable) *around {
	ctx, stop := context.WithCancel(context.Background())
	a := &around{t: t, ours: map[netip.Prefix]bool{}, left: map[netip.Prefix]int{}, said: map[any][]netip.Prefix{}, news: make(chan struct{}, 1), stop: stop, done: make(chan struct{})}
	if t.hear == nil { // a test's: it looks itself
		close(a.done)
		return a
	}
	if listen, err := t.hear(a.heard, a.again); err == nil {
		go listen(ctx)
	} else {
		log.Printf("netcfg: whether this network has routes of its own around the tunnel is looked at now and not again: %v", err)
	}
	go func() {
		defer close(a.done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.news:
			}
			began := time.Now()
			a.sweep()
			select { // it has a fifth of a processor at most, whatever comes
			case <-ctx.Done():
			case <-time.After(4 * time.Since(began)):
			}
		}
	}()
	return a
}

// known is t, with what is written by it kept in mind: from before it is in the table until it is
// there no more. By the thousand that takes a while, and what is on its way out is still ours.
func (a *around) known(t *routeTable) *routeTable {
	k := *t
	k.leave = a.leave
	k.write = func(changes []routeChange) error {
		var gone []routeChange
		come := map[string]bool{}
		for _, c := range changes {
			if !c.del {
				come[c.prefix] = true
				a.note(c)
			}
		}
		for _, c := range changes {
			if c.del && !come[c.prefix] {
				gone = append(gone, c)
			}
		}
		err := t.write(changes)
		a.note(gone...)
		return err
	}
	k.add = func(r routeSpec) (existed bool, err error) {
		a.leave(r.prefix, []routeSpec{r})
		a.note(routeChange{r, false})
		if existed, err = t.add(r); existed || err != nil {
			a.note(routeChange{r, true})
		}
		return existed, err
	}
	k.del = func(r routeSpec) error {
		err := t.del(r)
		a.leave(r.prefix, nil)
		a.note(routeChange{r, true})
		return err
	}
	return &k
}

func (a *around) note(changes ...routeChange) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range changes {
		if p, err := netip.ParsePrefix(c.prefix); err == nil && c.del {
			if delete(a.ours, p); a.gone != nil {
				a.gone[p] = true
			}
		} else if err == nil {
			a.ours[p] = c.iface == a.t.tun
		}
	}
}

// leave has those of want that lead outside be left to whoever has a route for them, in place of
// what by wanted before. What was done against such a one is undone.
func (a *around) leave(by any, want []routeSpec) {
	var out []netip.Prefix
	for _, r := range want {
		if p, err := netip.ParsePrefix(r.prefix); err == nil && r.iface != a.t.tun {
			out = append(out, p)
		}
	}
	a.mu.Lock()
	was := a.said[by]
	for _, p := range out {
		a.left[p]++
	}
	for _, p := range was {
		if a.left[p]--; a.left[p] > 0 {
			continue
		}
		delete(a.left, p)
		if _, own := a.ours[p]; !own {
			a.again() // there may be somebody's, which leads around the tunnel now
		}
	}
	if a.said[by] = out; len(out) == 0 {
		delete(a.said, by)
	}
	var changes []routeChange
	slices.SortFunc(a.halve, func(x, y routeSpec) int {
		return netip.MustParsePrefix(x.prefix).Bits() - netip.MustParsePrefix(y.prefix).Bits()
	})
	a.halve = slices.DeleteFunc(a.halve, func(h routeSpec) bool {
		p := netip.MustParsePrefix(h.prefix)
		if a.leads(netip.PrefixFrom(p.Addr(), p.Bits()-1).Masked(), true) {
			return false
		}
		delete(a.ours, p)
		changes = append(changes, routeChange{h, true})
		return true
	})
	a.out = slices.DeleteFunc(a.out, func(r routeSpec) bool {
		if a.leads(netip.MustParsePrefix(r.prefix), true) {
			return false
		}
		changes = append(changes, routeChange{r, false})
		return true
	})
	a.mu.Unlock()
	if len(changes) > 0 {
		if err := a.t.write(changes); err != nil {
			log.Printf("netcfg: %v", err)
		}
	}
}

// heard is told of a route that has come.
func (a *around) heard(p netip.Prefix, byGateway bool) {
	if a.mu.Lock(); a.leads(p, byGateway) || a.waits && p.Bits() == 0 {
		a.again()
	}
	a.mu.Unlock()
}

// again has the table looked at.
func (a *around) again() {
	select {
	case a.news <- struct{}{}:
	default: // it is to be
	}
}

// leads is whether a route for p would lead around the tunnel, if it is by a way out: it is none of
// ours nor of what is to go outside, and the narrowest of those about it leads into the tunnel. What
// is private stays the network's.
func (a *around) leads(p netip.Prefix, byGateway bool) bool {
	if _, own := a.ours[p]; own || a.left[p] > 0 || !byGateway || slices.ContainsFunc(privateNets, func(n netip.Prefix) bool { return n.Bits() <= p.Bits() && n.Contains(p.Addr()) }) {
		return false
	}
	for bits := p.Bits() - 1; bits >= 0; bits-- {
		about := netip.PrefixFrom(p.Addr(), bits).Masked()
		if inside, own := a.ours[about]; own || a.left[about] > 0 {
			return inside
		}
	}
	return false
}

var privateNets = func() (nets []netip.Prefix) {
	for _, s := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16", "127.0.0.0/8", "224.0.0.0/3", "fc00::/7", "fe80::/10", "ff00::/8"} {
		nets = append(nets, netip.MustParsePrefix(s))
	}
	return nets
}()

// sweep sees to those that are in the table. An interface with no default route is not looked at:
// that is another tunnel's, which was given its routes for what is behind it.
func (a *around) sweep() {
	given := a.t.given
	if given == nil {
		given = a.t.snapshot
	}
	a.mu.Lock()
	a.gone = map[netip.Prefix]bool{}
	a.mu.Unlock()
	now, err := given()
	type way struct {
		iface string
		v6    bool
	}
	ways, theirs := map[way]bool{}, map[routeSpec]netip.Prefix{}
	for r := range now {
		if p, err := netip.ParsePrefix(r.prefix); err == nil && r.iface != a.t.tun {
			if theirs[r] = p; p.Bits() == 0 {
				ways[way{r.iface, p.Addr().Is6()}] = true
			}
		}
	}
	a.mu.Lock()
	var changes []routeChange
	var said []string
	gone := a.gone
	if a.gone = nil; err == nil {
		a.waits = false
	}
	for r, p := range theirs {
		if gone[p] {
			a.again() // there may be somebody's in its place
			continue
		}
		if !a.leads(p, r.gateway != "") {
			continue
		}
		if !ways[way{r.iface, p.Addr().Is6()}] {
			a.waits = true
			continue
		}
		if p.IsSingleIP() {
			changes, a.out = append(changes, routeChange{r, true}), append(a.out, r)
			said = append(said, p.String())
			continue
		}
		more := false
		for _, h := range halves(p) {
			if _, own := a.ours[h]; !own {
				half := routeSpec{prefix: h.String(), iface: a.t.tun}
				changes, a.halve, a.ours[h], more = append(changes, routeChange{half, false}), append(a.halve, half), true, true
			}
		}
		if more {
			said = append(said, p.String())
		}
	}
	a.mu.Unlock()
	if len(changes) == 0 {
		return
	}
	err = a.t.write(changes)
	slices.Sort(said)
	log.Printf("netcfg: this network has routes of its own around the tunnel, for %s: what is sent there goes into the tunnel all the same (route.direct is for what is not to)", strings.Join(said[:min(len(said), 8)], ", "))
	if err != nil {
		log.Printf("netcfg: %v", err)
	}
}

func halves(p netip.Prefix) [2]netip.Prefix {
	b, at := p.Addr().AsSlice(), p.Bits()
	b[at/8] |= 0x80 >> (at % 8)
	upper, _ := netip.AddrFromSlice(b)
	return [2]netip.Prefix{netip.PrefixFrom(p.Addr(), at+1), netip.PrefixFrom(upper, at+1)}
}

// Close leaves the table as the network had it.
func (a *around) Close() {
	a.stop()
	<-a.done
	var changes []routeChange
	for _, r := range a.halve {
		changes = append(changes, routeChange{r, true})
	}
	for _, r := range a.out {
		changes = append(changes, routeChange{r, false})
	}
	if len(changes) > 0 {
		_ = a.t.write(changes) // an interface that is gone took its own
	}
	a.halve, a.out = nil, nil
}
