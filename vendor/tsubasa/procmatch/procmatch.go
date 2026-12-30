// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package procmatch says which program a connection of this machine is of, by the end that it has
// here: address, port, and TCP or UDP. The system's own table has it, on Windows
// GetExtendedTcpTable and GetExtendedUdpTable (iphlpapi), on Linux /proc/net and what each process
// has open in /proc.
//
// The table is read whole, which takes from a third of a millisecond to some tens; but Linux is asked
// for a few connections alone, in a twentieth of one. What is said is of that moment: a connection that is
// newer is not in it.
package procmatch

import (
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Proto is the transport protocol of a flow.
type Proto uint8

const (
	TCP Proto = iota
	UDP
)

func (p Proto) String() string {
	if p == UDP {
		return "udp"
	}
	return "tcp"
}

// Process identifies the owner of a flow.
type Process struct {
	PID    uint32 // OS process id (0 if unknown)
	Exe    string // full executable path, "" if it could not be resolved
	Name   string // lower-cased base name, e.g. "chrome.exe" (the routing key)
	Script string // and of one that runs a script, as python does, that one's path as it was given: scriptIn
}

// Flow is one row of the OS connection table, with its owning process.
type Flow struct {
	Proto      Proto
	LocalIP    netip.Addr
	LocalPort  uint16
	RemoteIP   netip.Addr // zero for UDP (the table has no peer)
	RemotePort uint16
	Opening    bool // a TCP connection that has not been answered yet
	Listening  bool // no connection: it takes them in
	Process    Process
}

// End is a connection, or datagrams between two, as this machine has it.
type End struct {
	Proto         Proto
	Local, Remote netip.AddrPort
}

// Matcher finds out whose connections are.
type Matcher interface {
	// Read is the system's table as it is now. Of some connections alone, if any are given: it may
	// have others besides.
	Read(of ...End) (*Table, error)
}

// Table is a scoreboard of this machine: connections that it has, and whose they are.
type Table struct {
	flows []Flow
	byKey map[uint32][]int

	mu    sync.Mutex
	known map[uint32]Process // by their numbers, where a system's table has those alone (programOf)
}

// NewTable is one that has these.
func NewTable(flows []Flow) *Table {
	t := &Table{flows: flows, byKey: make(map[uint32][]int, len(flows)), known: map[uint32]Process{}}
	for i := range flows {
		k := key(flows[i].Proto, flows[i].LocalPort)
		t.byKey[k] = append(t.byKey[k], i)
	}
	return t
}

// baseName returns the lower-cased final path element, handling both / and \
// separators so it works on any OS regardless of where the path came from.
func baseName(path string) string {
	return strings.ToLower(path[strings.LastIndexAny(path, `/\`)+1:])
}

// key packs (proto, port) into a single comparable map key.
func key(proto Proto, port uint16) uint32 { return uint32(proto)<<16 | uint32(port) }

// Find is whose the end is; there is false where t, which may be nil, has none such. p is nobody where the
// system does not say whose it is, or a Matcher of some programs alone knows it to be of none of them.
func (t *Table) Find(localIP netip.Addr, localPort uint16, proto Proto) (p Process, there bool) {
	if t == nil {
		return p, false
	}
	for _, i := range t.byKey[key(proto, localPort)] {
		switch f := &t.flows[i]; {
		case f.LocalIP == localIP && f.Process.PID != 0:
			return t.full(f.Process), true
		case f.LocalIP == localIP:
			there = true
		case f.LocalIP.IsUnspecified() && (bothFamilies || f.LocalIP.Is4() == localIP.Is4()):
			if there = true; f.Process.PID != 0 {
				p = f.Process
			}
		}
	}
	return t.full(p), there
}

// All returns every connection in it.
func (t *Table) All() []Flow {
	if t == nil {
		return nil
	}
	flows := append([]Flow(nil), t.flows...)
	for i := range flows {
		flows[i].Process = t.full(flows[i].Process)
	}
	return flows
}

// full is p with its name, if the table had its number alone.
func (t *Table) full(p Process) Process {
	if programOf == nil || p.PID == 0 || p.Name != "" {
		return p
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	q, ok := t.known[p.PID]
	if !ok {
		q = programOf(p.PID)
		t.known[p.PID] = q
	}
	return q
}

// Latest is the last Table there was, for who asks for one connection after another.
type Latest struct {
	Matcher
	gate  refreshGate // bounds re-reads on a miss
	table atomic.Pointer[Table]
}

// Find is whose e is. Where the last table has nobody for it another is read, unless that was done just now
// (refreshGate).
func (l *Latest) Find(e End) (p Process, ok bool) {
	if p, _ = l.table.Load().Find(e.Local.Addr(), e.Local.Port(), e.Proto); p.PID == 0 {
		if !l.gate.refresh(func() error { _, err := l.Read(e); return err }) {
			return Process{}, false
		}
		p, _ = l.table.Load().Find(e.Local.Addr(), e.Local.Port(), e.Proto)
	}
	return p, p.PID != 0
}

func (l *Latest) Read(of ...End) (*Table, error) {
	t, err := l.Matcher.Read(of...)
	if err == nil {
		l.table.Store(t)
	}
	return t, err
}

// refreshDuty bounds what Latest reads to one part in refreshDuty of the caller's time: after a read
// that took d, the next four d of misses do without.
const refreshDuty = 5

// refreshGate decides whether a miss may re-read the table now.
type refreshGate struct {
	mu    sync.Mutex
	next  time.Time        // no re-read on a miss before this
	now   func() time.Time // clock; tests replace it
	count int              // re-reads run
	spent time.Duration    // and the time they took
}

func (g *refreshGate) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// refresh runs fn unless a re-read is not yet due, and reports whether it ran and
// succeeded.
func (g *refreshGate) refresh(fn func() error) bool {
	start := g.clock()
	g.mu.Lock()
	early := start.Before(g.next)
	g.mu.Unlock()
	if early {
		return false
	}
	err := fn()
	end := g.clock()
	took := end.Sub(start)
	g.mu.Lock()
	g.next = end.Add((refreshDuty - 1) * took)
	g.count++
	g.spent += took
	g.mu.Unlock()
	return err == nil
}
