// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/AFK-in-RL/tsubasa/checksum"
	"github.com/AFK-in-RL/tsubasa/tun"
)

// tunDevice is the slice of *tun.Device the hub needs (so tests can fake it).
type tunDevice interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	SetReadDeadline(time.Time) error
}

// tunHub makes the VPN-mode server multi-client. A single device reader demuxes
// each reply packet to the session that owns its inner destination IP, instead
// of every session racing to read the shared device (which limited the plain
// NewTunServer to one client). Client→server packets are written to the device
// here too (the kernel routes/NATs them out), and the session registers its
// inner IP the first time it sends, so replies find their way home.
type tunHub struct {
	dev  tunDevice
	own  []netip.Prefix // this server's addresses in the tunnel, each with the tunnel's network
	mu   sync.RWMutex
	byIP map[netip.Addr]hubRoute // inner client IP -> owning session + its deliver fn
	kept eventLog                // packets of one client for another that were dropped
	node *Mesh                   // this server's, which takes what is for another node; nil: it is none
}

// hubRoute is a reply route plus the opaque token of the session that owns it, so
// unregister can refuse to delete a route a newer session has taken over (the
// same inner IP re-homing onto a fresh session on a transport switch).
type hubRoute struct {
	owner   any
	deliver deliver   // nil: it is owner's, and has yet to be said how
	was     *hubRoute // who had it until owner came with it, and has it again if that lets go of it; nil: nobody
}

// deliver sends a packet to a client: with what else out has for clients, or if that is nil at
// once. The packet is the caller's again.
type deliver func(pkt []byte, out *outgoing)

func newTunHub(dev tunDevice) *tunHub {
	return &tunHub{dev: dev, byIP: make(map[netip.Addr]hubRoute)}
}

// register has what is for ip go to owner. What is for the server itself stays here, whoever says that he has the address.
func (h *tunHub) register(ip netip.Addr, owner any, deliver deliver) {
	if !h.isOwn(ip) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.byIP[ip] = hubRoute{owner: owner, deliver: deliver}
	}
}

// lets has owner have ip until it is known whether who had it is there, which it says: of several that come at one time
// that is who had it before any of them.
func (h *tunHub) lets(ip netip.Addr, owner any, deliver deliver) (had any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := hubRoute{owner: owner, deliver: deliver}
	switch was, ok := h.byIP[ip]; {
	case ok && was.owner == owner:
		r.was = was.was
	case ok && was.was != nil && was.was.owner == owner: // it says so again, and has it back
	case ok && was.was != nil:
		had, r.was = was.was.owner, was.was
	case ok:
		had, r.was = was.owner, &was
	}
	h.byIP[ip] = r
	return had
}

// passes gives owner what from has of ip.
func (h *tunHub) passes(ip netip.Addr, from, owner any, deliver deliver) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch r := h.byIP[ip]; {
	case r.owner == from:
		r.owner, r.deliver = owner, deliver
		h.byIP[ip] = r
	case r.was != nil && r.was.owner == from:
		r.was = &hubRoute{owner: owner, deliver: deliver}
		h.byIP[ip] = r
	}
}

func (h *tunHub) isOwn(ip netip.Addr) bool {
	return slices.ContainsFunc(h.own, func(p netip.Prefix) bool { return p.Addr() == ip })
}

// owner is the session that has ip.
func (h *tunHub) owner(ip netip.Addr) any {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.byIP[ip].owner
}

// lend gives owner an address that nobody has, the last such of nets, of those that may is true of; the zero one: there is none.
func (h *tunHub) lend(nets []netip.Prefix, may func(netip.Addr) bool, owner any) netip.Addr {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range nets {
		a, tries := lastOf(p), 0
		if p.Addr().Is4() && p.Bits() < 31 {
			a = a.Prev() // the last is everybody's, and the first nobody's
		}
		for ; p.Contains(a) && (p.IsSingleIP() || a != p.Masked().Addr()) && tries < 1<<12; a, tries = a.Prev(), tries+1 {
			if _, has := h.byIP[a]; !has && !h.isOwn(a) && may(a) {
				h.byIP[a] = hubRoute{owner: owner}
				return a
			}
		}
	}
	return netip.Addr{}
}

func lastOf(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// unregister removes ip's route only if owner still owns it. A stale session being
// reaped therefore cannot delete a newer session that re-homed the same inner IP
// (the dual-server transport=auto switch lands the client on a different Server's
// session that shares this hub).
func (h *tunHub) unregister(ip netip.Addr, owner any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch r, ok := h.byIP[ip]; {
	case !ok:
	case r.owner == owner && r.was != nil:
		h.byIP[ip] = *r.was
	case r.owner == owner:
		delete(h.byIP, ip)
	case r.was != nil && r.was.owner == owner:
		r.was = nil
		h.byIP[ip] = r
	}
}

// fromClient takes a packet a client sent. One for an inner address another
// client holds never reaches the device: with reach it is handed to that
// client, and without it is dropped. Everything else goes to the device.
func (h *tunHub) fromClient(owner any, pkt []byte, reach bool, logf func(string, ...any)) error {
	if _, dst, ok := innerIPs(pkt); ok {
		h.mu.RLock()
		r := h.byIP[dst]
		h.mu.RUnlock()
		if r.deliver != nil && r.owner != owner {
			if reach {
				r.deliver(pkt, nil)
			} else if n, due := h.kept.count(time.Now()); due {
				logf("dropped %d packet(s) of one client for another, the latest for %v: -client-to-client lets them through", n, dst)
			}
			return nil
		}
	}
	if h.node != nil {
		if w := h.node.clients.Load(); w != nil && w.takes(pkt) {
			return nil
		}
	}
	return h.writeToDevice(pkt)
}

// holds reports whether a client holds inner address ip.
func (h *tunHub) holds(ip netip.Addr) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.byIP[ip].deliver != nil
}

func (h *tunHub) writeToDevice(pkt []byte) error {
	_, err := h.dev.Write(pkt)
	return err
}

// run reads reply packets from the device and routes each to the session that
// owns its inner destination IP, until ctx is cancelled.
func (h *tunHub) run(ctx context.Context) error {
	defer untilDone(ctx, h.dev)()
	buf := make([]byte, maxDatagram)
	var out outgoing
	at, _ := h.dev.(interface{ More([]byte) (int, bool) })
	for ctx.Err() == nil {
		n, err := h.dev.Read(buf)
		if err != nil {
			if woken(h.dev, err) == errUpTimeout {
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("relay: TUN hub read: %w", err)
		}
		for taken := 1; ; taken++ {
			if _, dst, ok := innerIPs(buf[:n]); ok {
				h.mu.RLock()
				r := h.byIP[dst]
				h.mu.RUnlock()
				if r.deliver != nil {
					r.deliver(buf[:n], &out)
				} else if h.node != nil { // it is no client's: another node's, or nobody's
					h.node.FromHere(buf[:n])
				}
			}
			if at == nil || taken == togetherMost { // it may never be empty, and one server's packets wait for another's
				break
			}
			var more bool
			if n, more = at.More(buf); !more {
				break
			}
		}
		out.send()
	}
	return nil
}

// hasAddr reports whether list already holds ip.
func hasAddr(list []netip.Addr, ip netip.Addr) bool {
	for _, a := range list {
		if a == ip {
			return true
		}
	}
	return false
}

// innerIPs extracts the source and destination IP of an IPv4 or IPv6 packet.
func innerIPs(pkt []byte) (src, dst netip.Addr, ok bool) {
	if len(pkt) < 1 {
		return netip.Addr{}, netip.Addr{}, false
	}
	switch pkt[0] >> 4 {
	case 4:
		if len(pkt) < 20 {
			return netip.Addr{}, netip.Addr{}, false
		}
		ihl := int(pkt[0]&0x0f) * 4
		total := int(pkt[2])<<8 | int(pkt[3])
		if ihl < 20 || ihl > len(pkt) || total < ihl || total != len(pkt) {
			return netip.Addr{}, netip.Addr{}, false
		}
		return netip.AddrFrom4([4]byte{pkt[12], pkt[13], pkt[14], pkt[15]}),
			netip.AddrFrom4([4]byte{pkt[16], pkt[17], pkt[18], pkt[19]}), true
	case 6:
		if len(pkt) < 40 {
			return netip.Addr{}, netip.Addr{}, false
		}
		payloadLen := int(pkt[4])<<8 | int(pkt[5])
		if 40+payloadLen != len(pkt) {
			return netip.Addr{}, netip.Addr{}, false
		}
		var s, d [16]byte
		copy(s[:], pkt[8:24])
		copy(d[:], pkt[24:40])
		return netip.AddrFrom16(s), netip.AddrFrom16(d), true
	}
	return netip.Addr{}, netip.Addr{}, false
}

// hubUpstream is a session's write-only upstream in hub mode: client packets go
// to the shared device; replies are delivered by the hub's reader, so ReadApp is
// never used (the per-session pumpUpstream loop is not started in hub mode).
type hubUpstream struct{ h *tunHub }

func (u *hubUpstream) WriteApp(app []byte) error { return u.h.writeToDevice(app) }
func (u *hubUpstream) ReadApp() ([]byte, error)  { return nil, errUpTimeout }
func (u *hubUpstream) Close() error              { return nil }

// registerHub records each inner (source) address a session sends from, so the
// hub can route replies back to it. Every distinct address gets its own route:
// a client is not one address — a TUN coming up emits IPv6 link-local traffic
// before any IPv4, and registering only the first one seen would leave its real
// address unrouted. addInner makes the add atomic against the reorderLoop (the
// second writeUp caller) and the reaper's read, and caps how many a session may
// claim; ss owns each route, so a later re-home onto a different session is not
// clobbered when this one is reaped. The deliver closure encodes one reply over
// the session's link to its current peer.
func (s *Server) registerHub(ss *serverSession, clientPkt []byte) {
	src, _, ok := innerIPs(clientPkt)
	if !ok || !ss.addInner(src) {
		return
	}
	if o, ok := s.hub.owner(src).(*serverSession); ok && !o.gone() && containsAddr(s.hub.own, src) {
		s.claims(ss, src, o) // a packet has overtaken the client's word (holds), or is from one that gives none
		return
	}
	s.takes(ss, src)
}

// Two of one address.
//
// Two devices may come with the same address in the tunnel: by one configuration, or by addresses that each drew for
// itself. The later goes by another here, a free one of the tunnel's: its packets have that in the place of its own from
// here on, and what comes for that goes to it as for its own. Neither of the two need know.
//
// But mostly who comes with an address that somebody has is that same client, begun again, and whom it had its session
// with before is nobody any more. So it has the address at once, and whoever had it is asked whether he is there. Is something
// that went to him after that known to have arrived, then there are two, and he keeps it. A client that has moved to a
// new session answers on the old one no longer, and says so besides (inPlaceOf).
//
// An address that is none of the tunnel's is of a device behind a client, which may be behind another by now: the later has it.

// alias is an address of a client's, and what it goes by here.
type alias struct{ is, as netip.Addr }

// claim is an address of a session's that another has come with.
type claim struct {
	ip netip.Addr
	by *serverSession
	of *Server // by's
}

// takes has the hub send what is for ip, an inner address that ss's client has come with, to ss.
func (s *Server) takes(ss *serverSession, ip netip.Addr) {
	if s.hub.isOwn(ip) {
		s.another(ss, ip)
	} else if o, ok := s.hub.lets(ip, ss, s.deliverTo(ss, ip)).(*serverSession); ok {
		s.claims(ss, ip, o)
	}
}

// claims has o, which has or had ip, be asked whether its client is there: else it is ss's.
func (s *Server) claims(ss *serverSession, ip netip.Addr, o *serverSession) {
	if o == ss || o.gone() || ss.heir.Load() != nil || ss.asked.Load() != 0 || ip.IsLinkLocalUnicast() { // ss is asked itself, or nothing is sent there
		return
	}
	c := claim{ip, ss, s}
	o.mu.Lock()
	first := !slices.Contains(o.claimed, c)
	if first {
		o.claimed = append(o.claimed, c)
		o.asked.Store(time.Now().UnixNano())
	}
	o.mu.Unlock()
	if first {
		o.ask()
	}
}

// stays is called once ss's client is known to be there still, whose addresses others have come with: it keeps them, and each of
// those goes by another. (Where there is none, all stays as it is until ss is gone.)
func (s *Server) stays(ss *serverSession) {
	claimed := ss.answers()
	if ss.heir.Load() != nil {
		return
	}
	for _, c := range claimed {
		if !hasAddr(ss.inners(), c.ip) {
			continue
		}
		ours, both := containsAddr(s.hub.own, c.ip), hasAddr(c.by.inners(), c.ip)
		if ours {
			s.hub.register(c.ip, ss, s.deliverTo(ss, c.ip))
		}
		if !both || ours && c.of.another(c.by, c.ip) {
			continue
		} else if !ours {
			s.crowded("two clients send from the address %v, and what comes back for it goes to the later one", c.ip)
		}
		ss.mu.Lock()
		ss.claimed = append(ss.claimed, c) // it is not asked for that again
		ss.mu.Unlock()
	}
}

// answers takes what ss was asked for.
func (ss *serverSession) answers() (claimed []claim) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	claimed, ss.claimed = ss.claimed, nil
	ss.asked.Store(0)
	return claimed
}

// another has ss's client go by another address here than ip, which is somebody else's.
func (s *Server) another(ss *serverSession, ip netip.Addr) (ok bool) {
	nets := s.hub.own
	if ss.key != nil && ss.key.allowed != nil {
		nets = ss.key.allowed
	}
	free := s.hub.lend(nets, func(a netip.Addr) bool { return a.Is4() == ip.Is4() && s.keys.mayHold(ss.key, a) }, ss)
	if !free.IsValid() {
		s.crowded("a client has the address %v in the tunnel, which is another's, and there is none free that it may have. It has its pages, and no answers to DNS or any other UDP: give it a tun-addr of its own", ip)
		return false
	}
	ss.mu.Lock()
	var all []alias
	if was := ss.aliases.Load(); was != nil {
		all = slices.Clone(*was)
	}
	if i := slices.IndexFunc(all, func(a alias) bool { return a.as == ip }); i >= 0 {
		all[i].as = free
	} else {
		all = append(all, alias{ip, free})
	}
	ss.aliases.Store(&all)
	if !ss.swaps(ip, free) { // it said that it has it, and may not
		ss.innerAddrs, ss.saidAddrs = append(ss.innerAddrs, free), append(ss.saidAddrs, free)
	}
	ss.mu.Unlock()
	s.hub.register(free, ss, s.deliverTo(ss, free))
	select {
	case <-ss.done:
		s.hub.unregister(free, ss) // it was closed meanwhile
	default:
	}
	s.cfg.notef("session %d: its address in the tunnel, %v, is another's, and it goes by %v here", ss.link.ID(), ip, free)
	return true
}

// swaps has ss hold one address for another, if it holds that (mu).
func (ss *serverSession) swaps(from, to netip.Addr) (held bool) {
	for _, all := range [][]netip.Addr{ss.innerAddrs, ss.saidAddrs} {
		if i := slices.Index(all, from); i >= 0 {
			all[i], held = to, true
		}
	}
	return held
}

// goesBy is what an address of its client's is here, and has is the reverse.
func (ss *serverSession) goesBy(a netip.Addr) netip.Addr {
	if all := ss.aliases.Load(); all != nil {
		for _, of := range *all {
			if of.is == a {
				return of.as
			}
		}
	}
	return a
}

func (ss *serverSession) has(a netip.Addr) netip.Addr {
	if all := ss.aliases.Load(); all != nil {
		for _, of := range *all {
			if of.as == a {
				return of.is
			}
		}
	}
	return a
}

// turns has a packet of ss's client's be from the address that it goes by.
func (ss *serverSession) turns(pkt []byte) {
	if ss.aliases.Load() == nil {
		return
	}
	if src, _, ok := innerIPs(pkt); ok {
		if as := ss.goesBy(src); as != src {
			checksum.Readdress(pkt, src, as)
		}
	}
}

// reclaim looks for ss's inner addresses where other sessions have them, once its client was heard.
func (s *Server) reclaim(ss *serverSession) {
	now := time.Now()
	if now.UnixNano()-ss.reclaimed.Load() < int64(reclaimEvery) {
		return
	}
	ss.reclaimed.Store(now.UnixNano())
	for _, ip := range ss.inners() {
		if o, ok := s.hub.owner(ip).(*serverSession); !ok || o != ss && o.gone() {
			s.hub.register(ip, ss, s.deliverTo(ss, ip))
		} else {
			s.claims(ss, ip, o)
		}
	}
}

// follow gives ss the inner addresses of old, whose client has moved there: as they are, and with whoever has come with one
// meanwhile.
func (s *Server) follow(ss, old *serverSession) {
	claimed := old.answers()
	if all := old.aliases.Load(); all != nil {
		ss.mu.Lock()
		ss.aliases.Store(all)
		for _, a := range *all {
			ss.swaps(a.is, a.as) // it may have said already what it has
		}
		ss.mu.Unlock()
		for _, a := range *all {
			s.hub.unregister(a.is, ss)
		}
	}
	for _, ip := range old.inners() {
		ss.addInner(ip)
		s.hub.passes(ip, old, ss, s.deliverTo(ss, ip))
	}
	for _, c := range claimed {
		c.of.claims(c.by, c.ip, ss)
	}
}

// holds takes a client's word for the inner addresses of one family it
// holds, those its key may have: the hub sends it what is for them from now,
// whoever had them, and no longer what is for one it said before and does
// not say now.
func (s *Server) holds(ss *serverSession, said []netip.Prefix, six bool) {
	for i, p := range said {
		if p.IsSingleIP() {
			as := ss.goesBy(p.Addr())
			said[i] = netip.PrefixFrom(as, as.BitLen())
		}
	}
	word, others := s.keys.taken(ss.key, said)
	var gone []netip.Addr
	ss.mu.Lock()
	ss.saidAddrs, ss.innerAddrs, gone = retake(ss.saidAddrs, ss.innerAddrs, word, six)
	ss.mu.Unlock()
	for _, a := range gone {
		s.hub.unregister(a, ss)
	}
	for _, a := range word {
		if hasAddr(ss.inners(), a) {
			s.takes(ss, a)
		}
	}
	for _, a := range others {
		s.another(ss, a)
	}
}

// retake is what a client's word for the addresses of one family it holds
// (six: IPv6) makes of those it said before and those it holds: both as they
// stand now, and the ones it has given up by not saying them again.
func retake(said, held, word []netip.Addr, six bool) (nowSaid, nowHeld, gone []netip.Addr) {
	for _, a := range said {
		switch {
		case a.Is6() != six:
			nowSaid = append(nowSaid, a)
		case !hasAddr(word, a):
			gone = append(gone, a)
		}
	}
	nowSaid = append(nowSaid, word...)
	for _, a := range held {
		if !hasAddr(gone, a) {
			nowHeld = append(nowHeld, a)
		}
	}
	for _, a := range word {
		if !hasAddr(nowHeld, a) && len(nowHeld) < maxInnerAddrs {
			nowHeld = append(nowHeld, a)
		}
	}
	return nowSaid, nowHeld, gone
}

// deliverTo sends a reply for ip, by which ss's client goes, over ss's link to its client, where that is now.
//
// It is not sendUp, in two things. What is sent to a client here does not
// keep its session: among several clients a packet for one's address comes
// from whoever sends there, and says nothing of whether the client is. And
// nothing is paced (-cc): the one loop that reads the device for every
// client would wait out one client's pace while the others' packets stood.
func (s *Server) deliverTo(ss *serverSession, ip netip.Addr) deliver {
	is := ss.has(ip)
	other := is != ip
	return func(reply []byte, out *outgoing) {
		if peer, _ := ss.snapshot(); peer == nil {
			return
		}
		if other {
			checksum.Readdress(reply, ip, is)
		}
		wires, err := ss.link.Encode(reply)
		if err != nil {
			return
		}
		if out != nil {
			out.of(s).add(ss, wires)
			return
		}
		now := s.together()
		now.add(ss, wires)
		now.send()
	}
}

// newMultiTunServerHub builds a multi-client UDP server bound to an existing hub
// whose reader is driven externally (the dual UDP+TCP orchestrator).
func newMultiTunServerHub(conn packetWire, hub *tunHub, cfg Config) *Server {
	hub.own = cfg.Inner
	s := NewServer(conn, nil, cfg)
	s.hub = hub
	s.hubExternal = true
	hub.node = cfg.Mesh
	up := &hubUpstream{h: hub}
	s.newUpstream = func(context.Context, uint32) (upConn, error) { return up, nil }
	return s
}

// NewMultiTunServer is a VPN-mode server that serves many clients over one TUN
// device, demultiplexing replies by inner destination IP. Each client must use a
// distinct inner (tun-addr) address. Unlike NewTunServer it is not single-client.
func NewMultiTunServer(conn packetWire, dev *tun.Device, cfg Config) *Server {
	s := newMultiTunServerHub(conn, newTunHub(dev), cfg)
	s.hubExternal = false // this Server owns and runs the hub reader
	return s
}
