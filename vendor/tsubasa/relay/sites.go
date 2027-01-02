// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/AFK-in-RL/tsubasa/internal/cc"
	"github.com/AFK-in-RL/tsubasa/link"
)

// Under a look a flow begins by asking for a site by its name, for anyone on the way to read.
// There are networks that do, and that behind a name they do not let through drop whatever the
// client sends to that address and port, for minutes; what the server sends still arrives
// (gfw.report/publications/usenixsecurity25/en).
//
// So the client has several names, and a server ports to spare (crypto.CapElsewhere). Every flow
// is the trial of its name: where nothing sent behind a hello arrives, the server is asked at
// another port, and at the old one too, each in the name of another site (dialServer). If the one
// answers and the other does not, and the hello was answered before, the name is not asked for again
// for a day (answerSilence).

// siteNames is what a client asks for that was given no name. Each serves HTTP/3, answers as the
// look's server does, takes a request behind the hello of one who comes again, and opened from
// where names are read (2026-12). All are served by one company, whose machines stand in the networks
// of a thousand others and whose datagrams grow as the look's server's do (link.GrowsFrom).
var siteNames = []string{
	"www.balenciaga.com", "www.beneteau.com", "www.bottegaveneta.com", "www.choicehotels.com",
	"www.concur.com", "www.dell.com", "www.etam.com", "www.frenchbee.com",
	"www.fullertonhotels.com", "www.hansgrohe.com", "www.hitachi-hightech.com", "www.intervalworld.com",
	"www.keurigdrpepper.com", "www.lacoste.com", "www.loewe.com", "www.maersk.com",
	"www.maxongroup.com", "www.moet.com", "www.parkhotelgroup.com", "www.repsol.com",
	"www.scalemates.com", "www.sephora.fr", "www.siriusxm.com", "www.statsperform.com",
	"www.swarovski.com", "www.trivago.com", "www.trivago.hk", "www.trivago.jp",
	"www.weatherford.com",
}

const (
	siteCutFor = 24 * time.Hour  // how long a name that was cut off is not asked for
	siteBehind = time.Second     // how soon after a hello the cut begins, at the most
	siteTries  = 3               // hellos in a name that a client was given before others get a turn
	siteKept   = time.Minute * 5 // how long a hello is remembered
	lineFor    = 24 * time.Hour  // and that a line has carried more than now
)

var siteLong = time.Minute / 2 // a silence behind an answered hello that lasts so long is no accident (tests shorten it)

// Sites is the scoreboard of the names that hellos ask for, of how far flows get, of the servers' further ports, and
// of which takes a handshake in thirds, for the clients and probes that share it.
type Sites struct {
	// Save, if set before the first client starts, is given what the next run should Know, when
	// that has changed.
	Save func(SitesKnown)

	mu     sync.Mutex
	known  SitesKnown
	doubt  string               // a name that may be cut off: not asked for meanwhile
	once   map[string]time.Time // names that were in doubt before, with no more to be said against them (again)
	tries  map[string]time.Time // and those that a flow is finding out about (try)
	odd    map[string]time.Time // by kind and atPort: since when flows that ask for one fall silent as no others do (cut)
	drawn  map[string][]string  // the order of siteNames for a password and a server
	hellos []siteHello
	turn   int64 // how far the ring of this machine's ports has been gone round (port)
	save   sync.Mutex
}

type SitesKnown struct {
	Cut   map[string]time.Time `json:"cut,omitempty"`   // names, and when each was cut off
	Ports map[string][]uint16  `json:"ports,omitempty"` // by server: its ports, the one that last answered first
	// Thirds is, by the address of a server that reads a handshake in thirds (crypto.CapThirds), the one
	// that this machine sent from when datagrams as long as those last passed both ways.
	Thirds map[string]string `json:"thirds,omitempty"`
	Far    map[string]Far    `json:"far,omitempty"`   // how far flows get, by what kind they are (Config.kindTo)
	Turn   int64             `json:"turn,omitempty"`  // how far the ring of ports may have been gone round, where that is ahead of the clock,
	Order  uint64            `json:"order,omitempty"` // and what draws this machine's order of them, with the password
	// Lines is what servers sent at to this machine, by lineName.
	Lines map[string]Line `json:"lines,omitempty"`
}

// Line is what the way from a server carried, and when.
type Line struct {
	cc.Resume
	At time.Time
}

// Far is how far flows of one kind get.
type Far struct {
	Cuts []int                `json:"cuts,omitempty"` // how many datagrams the last ones that were cut had carried, both ways together,
	At   time.Time            `json:"at"`             // and when the last fell silent
	On   map[string]time.Time `json:"on,omitempty"`   // the names whose flows went on past there, each with the port (atPort), and when,
	Off  map[string]time.Time `json:"off,omitempty"`  // and those whose did not
}

// atPort is a name as flows to a port ask for it. A network that knows it at 443 and 8443 may cut those that ask for it elsewhere.
func atPort(name string, port uint16) string { return name + ":" + strconv.Itoa(int(port)) }

func (k SitesKnown) clone() SitesKnown {
	far := make(map[string]Far, len(k.Far))
	for kind, f := range k.Far {
		far[kind] = f.clone()
	}
	return SitesKnown{Cut: maps.Clone(k.Cut), Ports: maps.Clone(k.Ports), Thirds: maps.Clone(k.Thirds), Far: far, Turn: k.Turn, Order: k.Order, Lines: maps.Clone(k.Lines)}
}

func (f Far) clone() Far {
	f.Cuts, f.On, f.Off = slices.Clone(f.Cuts), maps.Clone(f.On), maps.Clone(f.Off)
	return f
}

// count is after how many datagrams a flow is cut, by the middle of those that were, 0 for none, and whether that is a
// rule: others agree.
func (f Far) count() (n int, rule bool) {
	if len(f.Cuts) == 0 {
		return 0, false
	}
	n = slices.Sorted(slices.Values(f.Cuts))[(len(f.Cuts)-1)/2]
	agree := 0
	for _, c := range f.Cuts {
		if c < 2*n && n < 2*c {
			agree++
		}
	}
	return n, agree >= cutsBelieved
}

type siteHello struct {
	to       netip.AddrPort
	name     string
	at       time.Time
	answered bool
	squashed bool // another that went at once with it won the race
}

// Know adds what an earlier run knew.
func (s *Sites) Know(k SitesKnown) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.known, s.turn = k.clone(), max(s.turn, k.Turn)
}

// far is how far flows of a kind get, for all that is known.
func (s *Sites) far(kind string) Far {
	if s == nil {
		return Far{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.farLocked(kind)
}

func (s *Sites) farLocked(kind string) Far {
	f := s.known.Far[kind].clone()
	if time.Since(f.At) > siteCutFor {
		f.Cuts = nil
	}
	maps.DeleteFunc(f.Off, func(_ string, at time.Time) bool { return time.Since(at) > siteCutFor })
	return f
}

func (s *Sites) keepFar(kind string, f Far) {
	if s.known.Far == nil || len(s.known.Far) > 256 {
		s.known.Far = make(map[string]Far)
	}
	s.known.Far[kind] = f
	s.changed()
}

// cut notes that a flow was, after n datagrams, that was begun at one time and fell silent at another. Of those that were there
// already when the last one did nothing is noted: what ended that may have ended them; unless they got just as far as is the rule, for
// then it is that, however many of them find out at once. No name: one that was held to so few says nothing of the one that it asked
// for, and of the count all the same.
//
// One that is cut long before the others had the port of another before it, or its way to the server was shut; and one that got past there
// met with something else. Both are outside the guard band, and say nothing of its site, nor of the count.
func (s *Sites) cut(kind, name string, port uint16, n int, begun, fell time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tries, name) // whatever ended that: it finds out no more
	if name == byServer && n > 0 {
		n += knockCopies // the network has counted those as well
	}
	f, at := s.farLocked(kind), atPort(name, port)
	usual, rule := f.count()
	early, past := rule && n < 2*link.Spends(usual), rule && n >= 2*usual
	if f.At.After(begun) && (!rule || early || past) {
		return
	}
	f.At = fell
	if n > 0 && !past && (!early || name == "") {
		f.Cuts = append(f.Cuts, n)
		f.Cuts = f.Cuts[max(len(f.Cuts)-cutsKept, 0):]
	}
	since, again := s.odd[kind+at]
	_, on := f.On[at]
	switch {
	case name == "" || n >= flowGoesOn || past:
	case !again && (early || on || name == byServer): // once it may be so with any: it is asked for again
		if s.odd == nil {
			s.odd = make(map[string]time.Time)
		}
		s.odd[kind+at] = fell
	default:
		delete(f.On, at)
		if f.Off == nil {
			f.Off = make(map[string]time.Time)
		}
		switch f.Off[at] = fell; {
		case early:
			f.Off[at] = fell.Add(fell.Sub(since) - siteCutFor) // and then after as long as it has been so
		case name == byServer:
			f.Off[at] = fell.Add(min(fell.Sub(since), knockAgain) - knockAgain) // as in untried
		default:
			delete(s.odd, kind+at)
		}
	}
	s.keepFar(kind, f)
}

// goesOn notes that one went on past where another was cut, which was an accident then, unless that is a rule: it says which. One that the
// server began says nothing of those that were not.
func (s *Sites) goesOn(kind, name string, port uint16) (rule bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.farLocked(kind)
	if _, rule = f.count(); name == byServer {
		rule = true // one cut was enough to try that, and that it goes on is no sign that the cut was an accident
	} else if !rule {
		f.Cuts = nil
	}
	if f.On == nil {
		f.On = make(map[string]time.Time)
	}
	f.On[atPort(name, port)] = time.Now()
	delete(f.Off, atPort(name, port))
	delete(s.odd, kind+atPort(name, port))
	delete(s.tries, name)
	s.keepFar(kind, f)
	return rule
}

// try is the first of names that no other flow finds out about.
func (s *Sites) try(names []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		if time.Since(s.tries[name]) > siteTrial {
			if s.tries == nil {
				s.tries = make(map[string]time.Time)
			}
			s.tries[name] = time.Now()
			return name
		}
	}
	return names[0]
}

// Cut is the names that are cut off, and when they were.
func (s *Sites) Cut() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := maps.Clone(s.known.Cut)
	maps.DeleteFunc(cut, func(_ string, at time.Time) bool { return time.Since(at) > siteCutFor })
	return cut
}

// givenNames is the names that a client was given (Config.LookName).
func givenNames(given string) []string {
	return strings.FieldsFunc(given, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// said is a site as the log has it. One that the client was given is not named there: logs are shown around, and a name that
// gets through does so for as long as few know of it.
func (c Config) said(site string) string {
	if site == byServer {
		return "the server to begin it"
	}
	if i := slices.Index(givenNames(c.LookName), site); i >= 0 {
		return fmt.Sprintf("site %d of those given", i+1)
	}
	return site
}

// names is what to ask server for, the first first: the names the client was given, if any, and
// from the siteTries-th hello in a row for each without an answer on the others too; and else those it
// knows, in an order that the password draws for each server, so that all who come there ask for
// the same few and nobody else can tell which.
func (s *Sites) names(given string, psk []byte, server netip.AddrPort, unanswered int) []string {
	cut, doubt := map[string]time.Time(nil), ""
	if s != nil {
		cut = s.Cut()
		s.mu.Lock()
		doubt = s.doubt
		s.mu.Unlock()
	}
	off := func(name string) bool { _, is := cut[name]; return is || name == doubt }
	own := givenNames(given)
	if on := slices.DeleteFunc(slices.Clone(own), off); len(on) > 0 && unanswered < siteTries*len(own) {
		return on
	}
	all := append(own, slices.DeleteFunc(s.order(psk, server), func(n string) bool { return slices.Contains(own, n) })...)
	if on := slices.DeleteFunc(slices.Clone(all), off); len(on) > 0 {
		return on
	}
	return all
}

func (s *Sites) order(psk []byte, server netip.AddrPort) []string {
	at := string(psk) + " " + server.String()
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if all := s.drawn[at]; len(all) == len(siteNames) {
			return slices.Clone(all)
		}
	}
	draw := make(map[string]string, len(siteNames))
	for _, name := range siteNames {
		h := hmac.New(sha256.New, psk)
		h.Write([]byte("site " + server.String() + " " + name))
		draw[name] = string(h.Sum(nil))
	}
	all := slices.Clone(siteNames)
	slices.SortFunc(all, func(a, b string) int { return cmp.Compare(draw[a], draw[b]) })
	if s != nil {
		if s.drawn == nil || len(s.drawn) > 256 {
			s.drawn = make(map[string][]string)
		}
		s.drawn[at] = slices.Clone(all)
	}
	return all
}

// went notes a hello, and answered that it was.
func (s *Sites) went(to netip.AddrPort, name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hellos = slices.DeleteFunc(s.hellos, func(h siteHello) bool { return time.Since(h.at) > siteKept })
	s.hellos = append(s.hellos, siteHello{to: to, name: name, at: time.Now()})
}

func (s *Sites) answered(to netip.AddrPort, name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.hellos) - 1; i >= 0; i-- {
		if h := &s.hellos[i]; h.to == to && h.name == name {
			h.answered = true
			return
		}
	}
}

// squash has the hello that won the race stand for all that went at once with it, from began on: nothing more goes on the
// others' flows, and what falls silent later is not laid to them.
func (s *Sites) squash(won string, began time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.hellos {
		if h := &s.hellos[i]; h.name != won && !h.at.Before(began) {
			h.squashed = true
		}
	}
}

// behind is the name whose hello went to a place just before the time from which on nothing sent
// there arrives; "" for none. arrived is when the last went that did, the zero time for nothing.
// A hello that has begun the cut is answered itself, as a rule; those after it are not.
func (s *Sites) behind(to netip.AddrPort, arrived, since time.Time) (name string, answered bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.hellos { // in the order they went
		if h.squashed || h.to != to || h.at.After(since) || h.at.Before(arrived.Add(-siteBehind)) {
			continue
		}
		if h.answered || name == "" {
			name, answered = h.name, h.answered
		}
	}
	return name, answered
}

// doubts has a name not asked for until it is refused, or "" doubted in its place.
func (s *Sites) doubts(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doubt = name
}

// again reports whether a place fell silent behind a hello in a name that was not answered itself
// for the second time in a day. Once it may as well have been the place.
func (s *Sites) again(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.once, func(_ string, at time.Time) bool { return time.Since(at) > siteCutFor })
	if _, before := s.once[name]; before {
		return true
	}
	if s.once == nil {
		s.once = make(map[string]time.Time)
	}
	s.once[name] = time.Now()
	return false
}

// refuse notes that a name is cut off.
func (s *Sites) refuse(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known.Cut == nil {
		s.known.Cut = make(map[string]time.Time)
	}
	s.known.Cut[name] = time.Now()
	maps.DeleteFunc(s.known.Cut, func(_ string, at time.Time) bool { return time.Since(at) > siteCutFor })
	s.changed()
}

// refuse has a name that is cut off on the way not asked for any more.
func (c Config) refuse(name string) {
	c.Sites.refuse(name)
	c.notef("nothing arrives behind a hello that asks for %s, on the way to %v: no more is asked for it for a day", c.said(name), c.server)
}

// siteName is the site that the next hello asks for.
func (c Config) siteName() string {
	if c.site != "" && c.site != byServer {
		return c.site
	}
	return c.Sites.names(c.LookName, c.PSK, c.to, 0)[0]
}

// ports is the ports of a server as last kept, and keep keeps them.
func (s *Sites) ports(server netip.AddrPort) []uint16 {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.known.Ports[server.String()]
}

func (s *Sites) keep(server netip.AddrPort, ports []uint16) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Equal(s.known.Ports[server.String()], ports) {
		return
	}
	if s.known.Ports == nil || len(s.known.Ports) > 256 {
		s.known.Ports = make(map[string][]uint16)
	}
	s.known.Ports[server.String()] = ports
	s.changed()
}

// thirds says whether a handshake with server in thirds passes both ways from this machine at from, for
// all that is known. It is another network where it sends from elsewhere.
func (s *Sites) thirds(server netip.Addr, from net.IP) bool {
	if s == nil || from == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.known.Thirds[server.String()] == from.String()
}

// passes notes that it does; from nil: that it does not.
func (s *Sites) passes(server netip.Addr, from net.IP) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, is := server.String(), ""
	if from != nil {
		is = from.String()
	}
	switch {
	case s.known.Thirds[at] == is:
		return
	case is == "":
		delete(s.known.Thirds, at)
	case s.known.Thirds == nil || len(s.known.Thirds) > 256:
		s.known.Thirds = map[string]string{at: is}
	default:
		s.known.Thirds[at] = is
	}
	s.changed()
}

// lineName names the way from a server to this machine at from: another network has another address here.
func lineName(server netip.Addr, from net.IP, underTCP bool) string {
	return fmt.Sprintf("%v %v %v", server, from, underTCP)
}

// line is what is known of it, nil for nothing.
func (s *Sites) line(server netip.Addr, from net.IP, underTCP bool) *cc.Resume {
	if s == nil || from == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.known.Lines[lineName(server, from, underTCP)]; ok {
		return &l.Resume
	}
	return nil
}

// carries notes it: of a day the most, near enough, for what a line carries in its worst hour is little to begin by. (Another
// network can give this machine the same address: its line has another round trip.)
func (s *Sites) carries(server netip.Addr, from net.IP, underTCP bool, r cc.Resume) {
	if s == nil || from == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at := lineName(server, from, underTCP)
	if was, ok := s.known.Lines[at]; ok && was.Fits(r.MinRTT) && r.Bandwidth < 1.5*was.Bandwidth && time.Since(was.At) < lineFor {
		return
	}
	if s.known.Lines == nil || len(s.known.Lines) > 256 {
		s.known.Lines = make(map[string]Line)
	}
	s.known.Lines[at] = Line{r, time.Now()}
	s.changed()
}

// changed saves what is known, beside whoever waits. s.mu is held.
func (s *Sites) changed() {
	if s.Save == nil {
		return
	}
	go func() {
		s.save.Lock()
		defer s.save.Unlock()
		s.mu.Lock()
		k := s.known.clone()
		s.mu.Unlock()
		s.Save(k)
	}()
}
