// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
)

// Routes are those that a tunnel has in the system's table: into it, or outside it by the default
// route's gateway, as its own packets to the server go.
//
// That gateway changes: a cable is pulled and Wi-Fi takes over, a laptop joins another network. The
// system takes the routes of an interface that goes down with it, and leaves others to lead to a
// gateway that is not there. So as soon as it says that the way out is another, what leads outside
// is made again by that; what leads into the tunnel stays, and nothing gets past it meanwhile. Nor
// does it by a route that the network brings (around).
type Routes struct {
	t      *routeTable
	past   *around
	mu     sync.Mutex
	out    [2]routeSpec              // the way out for IPv4 and for IPv6: prefix left empty, all of it while there was none
	by     atomic.Pointer[routeSpec] // IPv4's, to be asked at any time
	sets   [2][]routesOut            // what goes by them
	host   *HostRoutes               // Hosts
	split  [2]*routeSet              // Split's, and what goes outside by them beside its servers
	beside [2][]string
	to     [2][]netip.Addr // where the tunnel's own packets go: that is outside, by whoever's route
	stop   context.CancelFunc
	done   chan struct{}
}

// routesOut are routes of which some lead outside: lay has them do that by out.
type routesOut interface {
	lay(out routeSpec) (taken []routeSpec, err error)
	Close()
}

// A routeTable is the system's, as Routes needs it (tableOf, one for each system).
type routeTable struct {
	name, tun string                                      // the tunnel's interface, and what routes call it
	out       func(v6 bool) (gw, iface string, err error) // the default route's next hop
	snapshot  func() (map[routeSpec]bool, error)
	write     func([]routeChange) error // in order, going on past one that fails
	add       func(routeSpec) (existed bool, err error)
	del       func(routeSpec) error                                                                       // one that is gone is no error
	leave     func(by any, want []routeSpec)                                                              // around.leave, nil: none is there
	reach     func(servers []string) []string                                                             // those that a route can lead to, nil: all
	inside    func(netip.Addr) bool                                                                       // whether what is sent there goes into the tunnel, or nowhere
	several   bool                                                                                        // a network may have a route by each interface
	given     func() (map[routeSpec]bool, error)                                                          // of those in it, what somebody gave the system; nil: all
	hear      func(each func(p netip.Prefix, byGateway bool), lost func()) (func(context.Context), error) // of routes that come
	dir       string                                                                                      // where the journals are, "" for none
	boot      int64
}

type routeChange struct {
	routeSpec
	del bool
}

// NewRoutes has none yet, and knows the way out.
func NewRoutes(tunName string) (*Routes, error) {
	t, err := tableOf(tunName)
	if err != nil {
		return nil, err
	}
	own := addrsOf(tunName) // once: a system can take its time over that
	t.name, t.inside = tunName, func(a netip.Addr) bool { return leavesFrom(own, a) }
	t.dir, t.boot = journalDir()
	t.hear = hearRoutes
	return newRoutes(t, Changes), nil
}

func newRoutes(t *routeTable, changes func(context.Context) <-chan struct{}) *Routes {
	ctx, stop := context.WithCancel(context.Background())
	past := newAround(t)
	r := &Routes{t: past.known(t), past: past, stop: stop, done: make(chan struct{})}
	news := changes(ctx)
	r.look()
	go func() {
		defer close(r.done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-news:
				r.look()
			}
		}
	}()
	return r
}

// look has what leads outside do that by the way out there is, if it does not.
func (r *Routes) look() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for v6, was := range r.out {
		gw, iface, err := r.t.out(v6 == 1)
		if err != nil {
			continue // there is none just now: the system says when there is
		}
		out := routeSpec{iface: iface, gateway: gw}
		if out == was && !r.astray(v6) && !r.unanswered(v6) {
			continue
		}
		if r.out[v6] = out; v6 == 0 {
			r.by.Store(&out)
		}
		if len(r.sets[v6]) == 0 {
			continue
		}
		if i, err := strconv.Atoi(iface); err == nil { // Windows
			if ifc, err := net.InterfaceByIndex(i); err == nil {
				iface = ifc.Name
			}
		}
		log.Printf("netcfg: this machine goes out by %s (%s) now, and what stays outside the tunnel with it", iface, gw)
		for _, s := range r.sets[v6] {
			if _, err := s.lay(out); err != nil {
				log.Print(err)
			}
		}
		for _, a := range r.to[v6] {
			if v6 == 0 && r.host != nil && r.t.inside(a) { // Keep found another's route for it, which has gone
				if err := r.host.Set(a, false); err != nil && !errors.Is(err, ErrHostRouteTaken) {
					log.Print(err)
				}
			}
		}
	}
}

// astray is whether something goes inside that is to be outside: what the tunnel's own packets go to, each by itself, for
// what has it outside may be somebody else's route; and of what is by ours one that speaks for all.
func (r *Routes) astray(v6 int) bool {
	at := slices.Clone(r.to[v6])
	for _, s := range r.sets[v6] {
		if s, ok := s.(*routeSet); ok {
			if i := slices.IndexFunc(s.mine, func(m routeSpec) bool { return m.iface != r.t.tun }); i >= 0 {
				at = append(at, netip.MustParsePrefix(s.mine[i].prefix).Addr())
				break
			}
		}
	}
	return slices.ContainsFunc(at, r.t.inside)
}

// goesTo notes where the tunnel's own packets go. (mu)
func (r *Routes) goesTo(servers ...netip.Addr) {
	for _, a := range servers {
		if a = a.Unmap().WithZone(""); !a.IsValid() {
			continue
		}
		at := &r.to[0]
		if a.Is6() {
			at = &r.to[1]
		}
		if !slices.Contains(*at, a) {
			*at = append(*at, a)
		}
	}
}

// unanswered is whether AnswerBack's way out has gone.
func (r *Routes) unanswered(v6 int) bool {
	return slices.ContainsFunc(r.sets[v6], func(s routesOut) bool { a, ok := s.(interface{ gone() bool }); return ok && a.gone() })
}

// Out is the way out of this machine for IPv4, empty for none: the interface, on Windows its index,
// and the gateway.
func (r *Routes) Out() (iface, gateway string) {
	if by := r.by.Load(); by != nil {
		return by.iface, by.gateway
	}
	return "", ""
}

// Into sends cidrs into the tunnel, but for those of servers that they cover. 0.0.0.0/0 goes in as
// its two halves, so that the default route stays. After an error none is left.
func (r *Routes) Into(cidrs []string, servers []*net.UDPAddr) error {
	inside4, inside6, err := splitCIDRs(cidrs)
	if err != nil {
		return err
	}
	servers4, servers6, err := serverPrefixes(servers)
	if err != nil {
		return err
	}
	for v6, f := range [2][2][]string{{inside4, servers4}, {inside6, servers6}} {
		pins, err := pinsFor(f[0], f[1])
		if err == nil {
			r.mu.Lock()
			r.goesTo(hostsOf(servers)...)
			_, err = r.put(v6, f[0], r.reached(pins), new([]string))
			r.mu.Unlock()
		}
		if err != nil {
			r.Close()
			return err
		}
	}
	return nil
}

// Split sends all of IPv4 into the tunnel but for direct (a country's networks) and the servers;
// those at an IPv6 address stay outside too, whoever routes IPv6 into it (SinkIPv6). After an
// error none is left.
func (r *Routes) Split(direct []string, servers []*net.UDPAddr) error {
	direct, err := normalizeIPv4CIDRs(direct)
	if err != nil {
		return err
	}
	servers4, servers6, err := serverPrefixes(servers)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.goesTo(hostsOf(servers)...)
	r.beside[0] = direct
	if r.split[0], err = r.put(0, []string{"0.0.0.0/0"}, r.reached(servers4), &r.beside[0]); err == nil {
		err = r.again(1, append(r.beside[1], r.reached(servers6)...))
	}
	r.mu.Unlock()
	if err != nil {
		r.Close()
	}
	return err
}

// Direct has other networks go outside in place of those that Split was given: one that is not
// among them any more goes into the tunnel.
func (r *Routes) Direct(direct []string) error {
	direct, err := normalizeIPv4CIDRs(direct)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.again(0, direct)
}

// Keep has one more server stay outside.
func (r *Routes) Keep(server netip.Addr) error {
	r.mu.Lock()
	r.goesTo(server)
	r.mu.Unlock()
	if server.Is4() {
		if err := r.Hosts().Set(server, false); !errors.Is(err, ErrHostRouteTaken) { // one that is there leads outside too
			return err
		}
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.again(1, append(r.beside[1], netip.PrefixFrom(server, 128).String()))
}

func hostsOf(servers []*net.UDPAddr) (at []netip.Addr) {
	for _, s := range servers {
		at = append(at, s.AddrPort().Addr())
	}
	return at
}

// again has beside be what goes outside besides Split's servers. (mu)
func (r *Routes) again(v6 int, beside []string) (err error) {
	r.beside[v6] = beside
	s := r.split[v6]
	if s == nil {
		r.split[v6], err = r.put(v6, nil, nil, &r.beside[v6])
		return err
	}
	if err = r.goesOut(v6, v6*len(beside)); err == nil {
		_, err = s.lay(r.out[v6])
	}
	r.past.again()
	return err
}

// goesOut says why nothing can go outside, if servers are to: of IPv6 there is nothing else beside. What goes
// direct of IPv4 does so once there is a way out (look), and into the tunnel until then.
func (r *Routes) goesOut(v6, servers int) error {
	if servers == 0 || r.out[v6].iface != "" {
		return nil
	}
	_, _, err := r.t.out(v6 == 1)
	return fmt.Errorf("the tunnel's servers have to stay outside it, and this machine has no way out for IPv%d: %v", 4+2*v6, err)
}

func (r *Routes) reached(servers []string) []string {
	if r.t.reach != nil {
		return r.t.reach(servers)
	}
	return servers
}

// put leads the networks inside, of one family, into the tunnel, and outside by the way out, with
// what is in beside by the time. (mu)
func (r *Routes) put(v6 int, inside, outside []string, beside *[]string) (*routeSet, error) {
	if len(inside)+len(outside)+len(*beside) == 0 {
		return nil, nil
	}
	if err := r.goesOut(v6, len(outside)+v6*len(*beside)); err != nil {
		return nil, err
	}
	s := newRouteSet(r.t, [2]string{"routes", "routes6"}[v6], func(out routeSpec) []routeSpec {
		if out.iface == "" {
			return tunnelRouteSpecs(inside, nil, r.t.tun, "", "")
		}
		return tunnelRouteSpecs(inside, slices.Concat(outside, *beside), r.t.tun, out.iface, out.gateway)
	})
	s.beside = r.t.several
	taken, err := s.lay(r.out[v6])
	if i := slices.IndexFunc(taken, func(t routeSpec) bool { return t.iface == r.t.tun }); i >= 0 && err == nil {
		err = fmt.Errorf("%s cannot be led into the tunnel: another route is there", taken[i].prefix)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	r.sets[v6] = append(r.sets[v6], s)
	r.past.again() // there may be some already that lead around these
	return s, nil
}

// SinkIPv6 is the function of that name, for this tunnel.
func (r *Routes) SinkIPv6() (undo func(), err error) {
	if undo, err = SinkIPv6(r.t.name); err == nil {
		r.past.note(routeChange{routeSpec{prefix: GlobalIPv6, iface: r.t.tun}, false})
		r.past.again()
	}
	return undo, err
}

// Hosts are the routes for single addresses beside these.
func (r *Routes) Hosts() *HostRoutes {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.host == nil {
		r.host = newHostRoutes(r.t, r.out[0])
		r.sets[0] = append(r.sets[0], r.host)
	}
	return r.host
}

// Ranges are routes for networks beside these, none yet.
func (r *Routes) Ranges() *RangeRoutes {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := newRangeRoutes(r.t, r.out[0])
	r.sets[0] = append(r.sets[0], s)
	return s
}

// Close takes all of them out.
func (r *Routes) Close() {
	r.stop()
	<-r.done
	r.past.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for v6, sets := range r.sets {
		for _, s := range slices.Backward(sets) {
			s.Close()
		}
		r.sets[v6] = nil
	}
	if r.host == nil {
		r.host = &HostRoutes{t: r.t} // closed: it makes none
	}
}

// leavesFrom is whether what this machine sends to a leaves from one of the addresses own, or not at
// all. Nothing is sent.
func leavesFrom(own []netip.Addr, a netip.Addr) bool {
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, 9)))
	if err != nil {
		return true
	}
	defer c.Close()
	return slices.Contains(own, c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap().WithZone(""))
}

// addrsOf are the addresses of the interface name.
func addrsOf(name string) (list []netip.Addr) {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return nil
	}
	addrs, _ := ifc.Addrs()
	for _, on := range addrs {
		if p, err := netip.ParsePrefix(on.String()); err == nil {
			list = append(list, p.Addr().Unmap())
		}
	}
	return list
}

// HasAddr reports whether a is one of the addresses of the interface name.
func HasAddr(name string, a netip.Addr) bool {
	return slices.Contains(addrsOf(name), a.Unmap().WithZone(""))
}
