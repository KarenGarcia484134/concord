// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/link"
)

// To lose a flow is weather, as to lose a datagram is. A path whose flow carries nothing any more goes on
// by another, in the same session, and what is open there notices nothing. What ended it nobody asks: how
// many datagrams it had carried both ends know (link/flow.go), and that is kept (Sites, Far), by where it
// went and the site that it asked for. The next goes by that.
//
// There are networks that let a flow to some addresses have a few tens of datagrams, both ways together, and
// then none until it has been silent for minutes, but for one that asks for a site they know
// (github.com/net4people/bbs/issues/490). Flows are opened there all the time, so what goes anyway finds out
// which sites those are:
//
//   - a flow asks for one whose flows went on, once there is one;
//   - until then the first path goes by one flow after another: the peer is told how many datagrams each has
//     (link.Credit), and the next stands by when those are spent;
//   - and any other asks for one of which nothing is known, and carries nothing else meanwhile.
//
// Some of those networks count what is begun inside alone. So that the server begins a flow (knock.go) is kept as a site is, under
// a name of its own, and the first to be tried.
//
// None of it is done without a flow that was cut, and none at all with Config.NoRenew.
const (
	// A flow that is cut after so many is as good as one that is not: the next one's hello is less than a
	// hundredth of them.
	flowGoesOn = 800
	// And with fewer than these it has had room for a hello and little else.
	flowLeast = 8
	// One cut may have been an accident, and was if the next goes on past there. Of the last few the middle counts: some
	// have the ports of one before them, and are cut sooner than others.
	cutsBelieved, cutsKept = 2, 5
	// After fewer than these it is taken for no accident until that is known: another flow finds it out, and what there is to carry
	// need not stand still a second time for it.
	cutSoon = 64
	// As many stand by as go one after another, so far apart, in the time that one takes to open.
	flowsApart = 30 * time.Millisecond
	// While one flow finds out about a site another does not, for so long.
	siteTrial = 10 * time.Second

	anySite = math.MaxInt // hellos unanswered: whatever there is to ask for (Config.knows)
)

// flowState is the flow that a path goes by, under a look, for what it asks for and how far that gets it.
type flowState struct {
	to   *net.UDPAddr
	link *link.Link
	path uint8

	mu      sync.Mutex
	cfg     Config              // what it goes by
	before  Config              // and what the one did whose place it took,
	fell    time.Time           // and when this one, or that one before it (onBy), fell silent
	was     atomic.Pointer[cqe] // and what became of that one, once it is known
	held    int                 // what it is lent on speculation, until it resolves whether that was cut; 0: it has
	stock   *pingPong           // what stands by for it and those after it, once that is so
	rests   bool                // clock-gated: it is cut soon, and another path's is not, which has all there is to carry
	waiting atomic.Bool         // it has said its hello, and has no answer yet
	used    bool                // the path goes by it, and it does not only stand by (begins)
	leaves  atomic.Bool         // another is being opened in its place (nextFlow)
}

// cqe is the completion of a flow: after how many datagrams it fell silent, and whether it was cut there, else it was an outage.
type cqe struct {
	carried int
	cut     bool
}

// stated is a wire that is given to a path with the state of its flow.
type stated struct {
	wireConn
	st *flowState
}

// parted is a path's wire and the state of its flow, nil if that is not kept.
func parted(w wireConn) (wireConn, *flowState) {
	switch w := w.(type) {
	case stated:
		return w.wireConn, w.st
	case *lookFlow:
		if !w.config().NoRenew {
			return w, &w.flowState
		}
	}
	return w, nil
}

// choice is what a flow asks for, and what is known of how far it gets.
type choice struct {
	site   string
	at     time.Time // when that was
	credit int       // so many datagrams, and then it is cut; 0: that has not been seen
	trial  int       // nothing is known: if it carries so many it goes on
	limps  bool      // those like it are cut early
}

// past is how many a flow has carried that goes on where this one is cut, for all that is known; 0: this one is not.
func (c choice) past() int {
	if !c.limps {
		return 0
	}
	return cmp.Or(c.trial, 2*c.credit)
}

// kindTo is the kind of a flow to an address of a server's, from this machine at from: how far it gets is another
// matter from another network, and under TCP headers.
func (c Config) kindTo(to netip.Addr, from net.IP) string {
	kind := to.String() + " from " + from.String()
	if c.Transport == "faketcp" {
		kind += " tcp"
	}
	return kind
}

// role is what a path is to the others.
type role int

const (
	carries role = iota // it carries what there is, and others may find out about sites
	lone                // it carries, and there is no other to do that
	scouts              // it is another, or that one carries
)

// known is the sites that a client may ask a server for, by how far the flows got that did, and after how many datagrams one of
// its kind is cut, 0 if none was; rule: and that is no accident.
type known struct {
	on, fresh, off []string
	cut            int
	rule           bool
	hopes          bool // of the fresh ones, some are the client's own: who gives a site knows that it gets through
}

// knows says that, with so many hellos unanswered in a row.
func (c Config) knows(unanswered int) (k known) {
	var far Far
	if !c.NoRenew {
		far = c.Sites.far(c.kind)
	}
	k.cut, k.rule = far.count()
	given, port := givenNames(c.LookName), c.to.Port()
	if k.rule && !slices.ContainsFunc(given, func(name string) bool { _, off := far.Off[atPort(name, port)]; return !off }) {
		unanswered = max(unanswered, siteTries*len(given)) // those the client was given do no better than others
	}
	for _, name := range c.Sites.names(c.LookName, c.PSK, c.server, unanswered) {
		if _, on := far.On[atPort(name, port)]; on {
			k.on = append(k.on, name)
		} else if _, off := far.Off[atPort(name, port)]; off {
			k.off = append(k.off, name)
		} else {
			k.fresh, k.hopes = append(k.fresh, name), k.hopes || slices.Contains(given, name)
		}
	}
	if c.knocks && k.cut < flowGoesOn && (k.rule || k.feared()) {
		if _, on := far.On[atPort(byServer, port)]; on {
			k.on, k.rule = append(k.on, byServer), true // no other is believed to go on for that
		} else if time.Since(far.Off[atPort(byServer, port)]) > knockAgain {
			k.fresh = slices.Insert(k.fresh, 0, byServer)
		}
	}
	return k
}

// early says that flows are cut before they have carried much, as a rule, and none is known to go on.
func (k known) early() bool { return k.rule && k.cut < flowGoesOn && len(k.on) == 0 }

// feared says that this may be so, one having been cut soon.
func (k known) feared() bool {
	return !k.rule && k.cut >= flowLeast && k.cut < cutSoon && len(k.on) == 0 && !k.hopes
}

// open is the sites that have nothing against them.
func (k known) open() []string {
	if !k.rule && !k.feared() || k.cut >= flowGoesOn {
		return append(k.on, k.fresh...)
	}
	return k.on
}

// beyond is how many a flow has carried that goes on where others were cut.
func (k known) beyond() int {
	if k.cut >= flowGoesOn {
		return 2 * k.cut
	}
	return min(2*max(k.cut, flowLeast), flowGoesOn)
}

// by is what a flow goes by that asks for one of the sites.
func (k known) by(site string, is role) choice {
	ch := choice{site: site, at: time.Now()}
	switch {
	case k.cut == 0:
	case k.cut < flowGoesOn && slices.Contains(k.on, site):
		ch.trial = k.beyond() // that this one does as well is noted
	case !k.rule && !k.feared():
		ch.trial = k.beyond() // was that an accident?
	case k.cut >= flowGoesOn:
		ch.credit = k.cut
	case is == carries && k.cut >= flowLeast || slices.Contains(k.off, site):
		ch.credit, ch.limps = k.cut, true
	default:
		if ch.trial, ch.limps = k.beyond(), true; is == scouts {
			ch.credit = link.OnTrial
		}
	}
	return ch
}

// choose is what the next flow of a path asks for, with so many hellos unanswered in a row. While nothing is known
// against that, it is the same as its last one did. Each path, nth among them, has a site of its own where the server
// stands for them all, as the connections of a page go to several.
func (c Config) choose(is role, nth, unanswered int) choice {
	k := c.knows(unanswered)
	if is == carries && len(k.fresh) > 0 && k.fresh[0] == byServer {
		k.fresh = k.fresh[1:] // another finds out: to ask for it takes a round trip, and may be for nothing
	}
	n := len(k.on) + len(k.fresh)
	if is != scouts || slices.Contains(k.off, c.shun) { // else one that is cut is no other: there is nothing to find out about it
		n += len(k.off)
	}
	if n > 1 {
		for _, of := range []*[]string{&k.on, &k.fresh, &k.off} {
			*of = slices.DeleteFunc(*of, func(name string) bool { return name == c.shun })
		}
	}
	of := k.open()
	if len(of) == 0 && len(k.fresh) > 0 && (is != carries || k.cut < flowLeast) {
		return k.by(c.Sites.try(k.fresh), is)
	}
	for _, others := range [][]string{k.off, k.fresh} {
		if len(of) == 0 {
			of = others
		}
	}
	if slices.Contains(of, c.site) {
		return k.by(c.site, is)
	}
	return k.by(of[(c.nth+nth)%len(of)], is)
}

// roleOf is what a path of l's session is.
func (k known) roleOf(l *link.Link, path uint8) role {
	switch {
	case slices.Contains(k.on, byServer):
		return carries // there is nothing to find out, and one that comes back is not begun by the server
	case l.IsApart(path) && l.OnApart():
		return lone
	case path != 0 || l.CarriedBeside(path) >= k.beyond():
		return scouts
	}
	return carries
}

// chooseOn is choose for a path of l's session.
func (c Config) chooseOn(l *link.Link, path uint8, is role) choice {
	nth := int(path)
	if !l.PeerAnnounced(crypto.CapElsewhere) {
		nth = 0 // it stands for one site
	}
	return c.choose(is, nth, 0)
}

// past is that of what the flow goes by.
func (f *flowState) past() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg.past()
}

// rest has the flow carry nothing while another path's goes on past where it is cut, and says whether it is not worth another
// either: no site is left to try.
func (f *flowState) rest() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	past := f.cfg.past()
	if rests := past > 0 && f.link.CarriedBeside(f.path) >= past; rests != f.rests {
		f.rests = rests
		f.lends()
	}
	if !f.rests {
		return false
	}
	k := f.cfg.knows(anySite)
	return k.early() && len(k.fresh) == 0
}

// tended says that the path has other flows by itself (goOn): this one is about to be left, or cut soon.
func (f *flowState) tended() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leaves.Load() || f.cfg.limps && !f.rests
}

// config is what the flow goes by.
func (f *flowState) config() Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg
}

// stocked says whether others stand by for the flow.
func (f *flowState) stocked() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stock != nil
}

// lends says how many datagrams the flow carries (link.Credit), and at how many there is something to do (goOn). Caller holds
// f.mu, or nobody else has f.
func (f *flowState) lends() {
	l, cfg := f.link, &f.cfg
	credit := cfg.credit
	switch {
	case f.rests:
		credit = link.OnTrial
	case credit == link.OnTrial && l.IsApart(f.path) && l.OnApart():
		credit = 0 // it carries all there is, whatever comes of it
	}
	if f.held > 0 && (credit == 0 || credit > f.held) {
		l.Credit(f.path, f.held)
		l.Mark(f.path, 0, false)
		return
	}
	l.Credit(f.path, credit)
	switch {
	case cfg.trial > 0 && f.waiting.Load():
		l.Mark(f.path, 0, false) // what finds out goes at once, and is to leave room for the answer to the hello
	case cfg.trial > 0:
		l.Mark(f.path, cfg.trial, true)
	case f.rests:
		l.Mark(f.path, 0, false)
	case credit > 0 && f.stock == nil:
		l.Mark(f.path, max(link.Spends(credit)/3, 1), false) // it is used: the next is to stand by
	case credit > 0:
		n := max(link.Spends(credit)-creditLate, 1)
		if !l.Has(crypto.CapCredit) {
			n = (n + 1) / 2 // the server does not stop there, and what it has under way comes as well
		}
		l.Mark(f.path, n, false)
	default:
		l.Mark(f.path, 0, false)
	}
}

// told resolves the speculation that a flow began on: whether the one before it was cut.
func (f *flowState) told() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.cfg.limps {
		k, at := f.cfg.knows(0), f.cfg.at
		f.cfg.choice = k.by(f.cfg.site, k.roleOf(f.link, f.path))
		f.cfg.at = at
	}
	f.held = 0
	f.lends()
}

// wentOn notes that the flow, if it was to find that out, goes on past where others were cut.
func (f *flowState) wentOn() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfg.trial == 0 {
		return false
	}
	if rule := f.cfg.Sites.goesOn(f.cfg.kind, f.cfg.site, f.cfg.to.Port()); rule && f.cfg.limps { // which it is stays here (said)
		what := "ask for one of the sites"
		if f.cfg.site == byServer {
			what = "the server begins"
		}
		f.cfg.notef("flows to %v that %s go on: on by those", f.to, what)
	}
	f.cfg.choice = choice{site: f.cfg.site, at: f.cfg.at}
	if f.cfg.serves == 0 { // else another path goes on by it (grant)
		f.lends()
	}
	return true
}

// begins is for a flow that a path has from here on. asked is what went last on the one before, if that fell silent.
func (f *flowState) begins(mw *multiWire, asked [][]byte) {
	f.mu.Lock()
	f.used = true
	l, credit, trial := f.link, f.cfg.credit, f.cfg.trial
	if len(asked) > 0 && l.PeerAnnounced(crypto.CapProbed) && !slices.Contains(f.cfg.knows(0).on, f.cfg.site) {
		// All that waits would go at once, and if the last was cut this one with it, before there was word of either. (One that is known
		// to go on is not.)
		f.held = max(l.Carried(f.path), 2*flowLeast)
	}
	if trial > 0 && credit > 0 {
		l.PathAnew(f.path) // measured from the beginning, for that is what it is there for
	} else {
		l.PathBack(f.path)
	}
	f.lends()
	f.mu.Unlock()
	switch {
	case len(asked) > 0:
		_, _ = mw.Write(l.AskCut(f.path, asked, func(carried int, cut bool) { f.was.Store(&cqe{carried, cut}) }))
	case credit > 0 && trial == 0:
		_, _ = mw.Write(l.HereOn(f.path)) // it has been answered, and what it carries is counted
	default:
		_, _ = mw.Write(l.KeepaliveOn(f.path))
	}
}

// goOn has the paths of l's session go on by other flows whose own carry nothing any more, or are about to be cut,
// and keeps how far they got.
func (c *Client) goOn(l *link.Link, tun wireConn) {
	mw, _ := tun.(*multiWire)
	if mw == nil {
		return
	}
	for path := range uint8(crypto.MaxPaths) {
		f := mw.stateOf(path)
		if f == nil {
			continue
		}
		if was := f.was.Swap(nil); was != nil {
			if was.cut {
				c.wasCut(l, mw, f, was.carried)
			} else {
				f.mu.Lock()
				before := f.before
				f.mu.Unlock()
				before.untried(true)
			}
			f.told()
		}
		if f.leaves.Load() || f.rest() {
			continue // nextFlow looks after it, or nobody
		}
		switch due := l.FlowDue(path); {
		case due && f.wentOn():
			c.grant(l, mw, f)
		case due && !f.stocked():
			f.mu.Lock()
			deep := f.cfg.depth(l.HandshakeRTT())
			if len(f.cfg.knows(0).on) > 0 {
				deep = f.cfg.depth(0) // the next is the last
			}
			if !l.Has(crypto.CapCredit) && !f.cfg.lookSegments() {
				deep = 1 // of the hellos for a path it knows the last alone, and the next one's has to wait
			}
			f.stock = c.standBy(l, f, f.cfg, deep)
			f.lends()
			k := f.cfg.knows(anySite)
			f.mu.Unlock()
			if k.early() || k.feared() {
				c.prefetch(l, mw, f, k) // none may be cut any more that would have one tried
			}
		case due || !f.waiting.Load() && l.FlowSilent(path):
			go c.nextFlow(l, mw, f)
		}
	}
}

// grant has the path that f is to find a way for go on by f itself, which is known to go on, and closes the one that this was found out by: a
// session has no more of them than it is to have.
func (c *Client) grant(l *link.Link, mw *multiWire, f *flowState) {
	f.mu.Lock()
	by, to, underTCP := f.path, uint8(f.cfg.serves-1), f.cfg.Transport == "faketcp"
	if f.cfg.serves == 0 {
		f.mu.Unlock()
		return
	}
	f.path, f.cfg.serves = to, 0
	f.mu.Unlock()
	silent := l.FlowSilent(to)
	if was := mw.stateOf(to); !silent && (was == nil || was.past() == 0) {
		mw.close(by) // that one has come to go on meanwhile
		l.ClosePath(by)
		return
	}
	if silent {
		l.FlowOver(to)
	}
	mw.move(by, to)
	l.ClosePath(by)
	f.begins(mw, nil)
	if silent && mw.flowsOf(underTCP) == 1 {
		c.sendAgain()
	}
}

// wasCut takes that the flow before f was cut after n datagrams, 0 for nobody knows.
func (c *Client) wasCut(l *link.Link, mw *multiWire, f *flowState, n int) {
	f.mu.Lock()
	cfg, fell := f.before, f.fell
	f.mu.Unlock()
	before, underTCP, of := cfg.knows(anySite), cfg.Transport == "faketcp", cfg.site
	if cfg.credit > link.OnTrial && cfg.trial == 0 {
		of = "" // it was held to so few, whatever it asked for
	}
	cfg.Sites.cut(cfg.kind, of, cfg.to.Port(), n, cfg.at, fell)
	c.cfg().logf("path %d: its flow to %v was cut after %d datagrams, having asked for %s", f.path, cfg.to, n, cfg.said(cfg.site))
	now := cfg.knows(anySite)
	if !now.early() && !now.feared() {
		return
	}
	if now.early() && !before.early() {
		c.cfg().notef("flows to %v are cut after %d datagrams or so: on by one after another, and looking for a site that they go on for", cfg.to, now.cut)
		if _, there := l.ApartPath(); cfg.auto && !underTCP && !there {
			go c.openUnderTCP(l, mw, c.cfg().logf) // to see how far flows get there
		}
	}
	if c.prefetch(l, mw, f, now); len(now.fresh) == 0 && len(before.fresh) > 0 {
		c.cfg().notef("flows to %v are cut after %d datagrams or so, whatever site they ask for: another address or another server may do better", cfg.to, now.cut)
	}
}

// prefetch has a path of its own find out about the sites of which nothing is known, where f's is the only one to that port: that has enough
// to do.
func (c *Client) prefetch(l *link.Link, mw *multiWire, f *flowState, k known) {
	cfg := f.config()
	underTCP := cfg.Transport == "faketcp"
	if len(k.fresh) == 0 || underTCP && cfg.auto || mw.flowsTo(f.to, underTCP) != 1 || !c.seeking.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.seeking.Store(false)
		if path, ok := l.SparePath(); ok {
			by := c.cfg().on(underTCP)
			by.serves = int(f.path) + 1
			if err := c.drawFlow(l, mw, path, placeAt(f.to), by); err != nil {
				c.cfg().logf("path %d: %v", path, err)
			}
		}
	}()
}

// pingPong is the flows that stand by for a path, each opened and answered: it goes by the one while the next is filled.
type pingPong struct {
	ready chan standing
	over  context.CancelFunc

	shut netip.AddrPort // where the last flow fell silent, which may be so of the place,
	from time.Time      // and when that was: what was opened there before is poisoned, if there is another place
}

type standing struct {
	wireConn
	used chan struct{} // closed once its turn is over
}

// A network that lets a flow have so many datagrams knows it by the port that it comes from, and counts on where the last one from there was,
// whoever had that, until it has been silent for minutes. The system draws a port that one of a few hundred before it had.
const (
	portFirst, portCount = 49152, 1 << 14  // those that are nobody's
	portRests            = 8 * time.Minute // before one is had again, if no more are needed than that allows
	portsAhead           = 32              // so many at a time the next run is told of, where they are
)

// port renames a flow onto the next of a ring of ports. It goes round by the clock, and further where more are needed, in an order that
// nobody on the way can tell, and that the next run goes on in where this one is. Each machine has its own: of two behind one address
// that share a password, one would follow at the heels of the other, onto ports that were all had a moment ago.
func (s *Sites) port(psk []byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known.Order == 0 && s.Save != nil {
		s.known.Order = rand.Uint64() | 1
		s.changed()
	}
	clock := time.Now().UnixNano() / int64(portRests/portCount)
	s.turn = max(s.turn+1, clock)
	if s.turn > max(clock, s.known.Turn) {
		s.known.Turn = s.turn + portsAhead
		s.changed()
	}
	x := int(s.turn % portCount)
	for i := range 4 { // a Feistel network of 14 bits
		h := hmac.New(sha256.New, psk)
		h.Write(binary.LittleEndian.AppendUint64([]byte{'p', byte(i), byte(x & 127)}, s.known.Order))
		x = x&127<<7 | x>>7 ^ int(h.Sum(nil)[0]&127)
	}
	return portFirst + x
}

// trips is within how many round trips a flow that opens is answered.
func (c Config) trips() int {
	if c.lookSegments() {
		return 3
	}
	return 2
}

// depth is how many stand by for a path whose flows are cut soon: enough for the time that one takes to open, which is long where the
// way is, and one more, for one of them may be lost.
func (c Config) depth(rtt time.Duration) int { return max(c.trips()+1, int(rtt/flowsApart)) }

// standBy has flows opened for f's path by cfg until the stock is over, or the session: so many stand by, or are under way, a part of
// them at each port that they may go to, for one that is shut is to hold up no other.
func (c *Client) standBy(l *link.Link, f *flowState, cfg Config, deep int) *pingPong {
	ctx, over := context.WithCancel(c.ctx)
	s, ats := &pingPong{ready: make(chan standing), over: over}, cfg.goesTo(f.to)
	for _, to := range ats {
		go c.fill(ctx, s, l, f.path, to, cfg, (deep+len(ats)-1)/len(ats), len(ats))
		cfg.nth++
	}
	return s
}

// fill is standBy at one port. A flow that is not answered in time gives its credit back, for it may be lost, or have the port of
// another that was cut; if the answer comes after all, that is one more.
func (c *Client) fill(ctx context.Context, s *pingPong, l *link.Link, path uint8, to *net.UDPAddr, cfg Config, deep, ports int) {
	obf := c.cfg().obf
	credit, soon := make(chan struct{}, deep), max(time.Duration(cfg.trips())*l.HandshakeRTT(), time.Millisecond) // by a clock's tick a near server answers in none
	for range deep {
		credit <- struct{}{}
	}
	var late atomic.Int64
	late.Store(int64(soon))
	open := func(cfg Config) {
		back := sync.OnceFunc(func() { credit <- struct{}{} })
		wait := time.AfterFunc(time.Duration(late.Load()), func() {
			late.Store(min(2*late.Load(), int64(handshakeTimeout)))
			back()
		})
		w, answered, err := cfg.openAsked(to, l, path, obf)
		if err != nil {
			c.cfg().logf("path %d: another flow to %v: %v", path, to, err)
			return
		}
		next, look := w.(*lookFlow)
		if look {
			if by := next.config(); by.site == byServer && wait.Stop() { // to have the server begin it took a round trip
				in := soon
				if by.findsOut() {
					in += lookResend // nobody waits for it: its hello may be lost once
				}
				wait.Reset(in)
			}
			in, done := context.WithTimeout(ctx, handshakeTimeout)
			answered = next.answeredBy(in)
			done()
		}
		if answered && wait.Stop() {
			late.Store(int64(soon))
		}
		if !answered || !s.hand(ctx, l, w) {
			if look {
				next.config().untried(answered)
			}
			_ = w.Close()
		}
		if answered {
			back()
		}
	}
	defer s.over()
	for ; ; cfg.nth += ports { // for another site, if it was not that one's fault
		select {
		case <-credit:
		case <-ctx.Done():
			return
		}
		if l.Left() {
			return
		}
		go open(cfg)
	}
}

// hand is a valid-ready handshake: w goes to who takes the next. It reports false if nobody will.
func (s *pingPong) hand(ctx context.Context, l *link.Link, w wireConn) bool {
	for next := (standing{w, make(chan struct{})}); ; {
		news := l.PathNews()
		if l.Left() {
			return false
		}
		select {
		case s.ready <- next:
			<-next.used
			return true
		case <-ctx.Done():
			return false
		case <-news:
		}
	}
}

// answeredBy reads the flow until its hello is answered, or ctx is over, and says which. Nobody else does yet.
func (f *lookFlow) answeredBy(ctx context.Context) bool {
	over := make(chan struct{})
	go func() {
		defer close(over)
		_, _ = f.Read(make([]byte, usualDatagram)) // nothing of the session's has gone there, and none comes
	}()
	select {
	case <-f.got:
	case <-ctx.Done():
	case <-over:
	}
	_ = f.SetReadDeadline(time.Now())
	<-over
	_ = f.SetReadDeadline(time.Time{})
	select {
	case <-f.got:
		return true
	default:
		return false
	}
}

// nextFlow has f's path go on by another flow, f being spent, or carrying nothing any more for all that is known: by one that
// stands by, or that opens now. If f fell silent both are asked at one moment, and f has the path again if it answers first;
// if of what went on it at that moment nothing has come, it was cut (link.AskCut).
func (c *Client) nextFlow(l *link.Link, mw *multiWire, f *flowState) {
	if l.Left() || !f.leaves.CompareAndSwap(false, true) {
		return
	}
	silent, asked := l.FlowSilent(f.path), [][]byte(nil)
	if silent {
		for range 3 {
			w := l.KeepaliveOn(f.path)
			asked = append(asked, w)
			_, _ = mw.Write(w)
		}
		c.nexts.Add(1)
		defer c.nexts.Add(-1)
	}
	f.mu.Lock()
	s, cfg, fell := f.stock, f.cfg, time.Now()
	f.fell = fell
	f.mu.Unlock()
	several := len(cfg.goesTo(f.to)) > 1
	if s == nil {
		if !several {
			cfg.shun = cfg.site
		}
		s = c.standBy(l, f, cfg, 1)
		defer s.over()
	}
	if silent && several {
		s.shut, s.from = placeAt(f.to), fell
	}
	for {
		news := l.PathNews()
		if l.Left() || silent && !l.FlowSilent(f.path) || mw.stateOf(f.path) != f { // the last: it goes on by one that was given to it (grant)
			f.leaves.Store(false)
			return
		}
		select {
		case <-news:
		case <-c.ctx.Done():
			return
		case next := <-s.ready:
			_, st := parted(next.wireConn)
			by := st.config()
			k := by.knows(0)
			stale := by.limps && (len(k.on) > 0 || k.cut == 0)                // it was opened before that was known, as the others were that stand by,
			late := stale || placeAt(st.to) == s.shut && by.at.Before(s.from) // or before that place was
			if late {
				by.untried(true)
				_ = next.Close()
			} else {
				if silent {
					c.cfg().logf("path %d: nothing arrives at %v by its flow any more, and by another it does at %v: on by that", f.path, f.to, st.to)
					c.wentOnAt.Store(time.Now().UnixNano())
				}
				c.onBy(l, mw, f, next.wireConn, asked)
			}
			close(next.used)
			if !late {
				return
			}
			if stale {
				s.over()
				f.mu.Lock()
				f.stock = nil
				f.mu.Unlock()
				s = c.standBy(l, f, cfg, cfg.depth(0))
				defer s.over()
			}
		}
	}
}

// onBy has f's path go on by the flow w, and its stock with it if that is cut soon as well. asked is what went last on f, if that
// fell silent.
func (c *Client) onBy(l *link.Link, mw *multiWire, f *flowState, w wireConn, asked [][]byte) {
	silent := l.FlowSilent(f.path)
	if silent {
		l.FlowOver(f.path)
	}
	_, st := parted(w)
	cut := st.config().credit > 0
	f.mu.Lock()
	if st.before, st.fell = f.cfg, f.fell; cut {
		st.stock, f.stock = f.stock, nil
	}
	f.mu.Unlock()
	if mw.set(f.path, w, nil) {
		st.begins(mw, asked)
	}
	if silent && mw.flowsOf(st.before.Transport == "faketcp") == 1 {
		c.sendAgain()
	}
}

// ends has nothing stand by for f any more.
func (f *flowState) ends() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stock != nil {
		f.stock.over()
	}
}

// FlowsCut says whether each flow to the server is cut after a few datagrams, for all that is known so far: another may do
// better.
func (c *Client) FlowsCut() (cut bool) {
	c.mu.Lock()
	l, tun := c.link, c.tun
	c.mu.Unlock()
	mw, _ := tun.(*multiWire)
	if l == nil || mw == nil {
		return false
	}
	for _, p := range l.Paths() {
		if p.Dead {
			continue
		}
		if f := mw.stateOf(p.ID); f == nil || f.past() == 0 {
			return false
		}
		cut = true
	}
	return cut
}

// creditLate is how many of the last that the peer sends on a flow may be lost, and this end knows still that it is spent.
const creditLate = 2

// goesOn reports whether a path of the session has just gone on by another flow.
func (c *Client) goesOn(within time.Duration) bool {
	return time.Now().UnixNano()-c.wentOnAt.Load() < int64(within)
}
