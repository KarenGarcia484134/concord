// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
)

// A path outlives its flows. The network may end one at any moment: a translator forgets it, the
// line that it was hashed to fails, or somebody on the way lets a flow have so many datagrams and
// then none. What was measured of the path stands, and it goes on by the next.
//
// How far a flow got, both ends know by the numbers of its datagrams, those of either way together. Where one was cut, that is
// the credit of those like it. The end that opens them says so to the other (crypto.CapCredit), and either has half: what the
// other has under way it could not know. The next is there before the last beat has gone.
type flow struct {
	credit atomic.Int32 // how many datagrams one carries, for all that is known; 0: any number
	marked atomic.Bool  // mark is set

	mu      sync.Mutex
	out, in uint64 // the counter of the first datagram on it, and how many had come on the path before,
	of      uint64 // of how many that went
	had     uint64 // how many of this end's the peer had then, which is known
	settled bool   // by its first report on this flow,
	has     uint64 // and how many it has by its last
	mark    int    // at how many datagrams it is looked at (FlowDue): of those that have gone one way, or,
	through bool   // of those that got through, both ways together
	told    uint64 // the peer has said what came of those before this counter,
	upTo    uint64 // and these went to see whether it goes on (train)

	// Of the flow before it: how many of the peer's came, and of this end's the peer had when it began, if that was settled.
	came, prior uint64
	sure        bool
}

const (
	answersIn  = 25 * time.Millisecond // an acknowledgement waits for 5 ms at the most, and a timer may be late by 15
	creditMost = 1<<16 - 1
	creditKept = 4  // at the least, and a fifth: for reports and questions, a virtual channel that asks nobody whether it may go
	trainMost  = 64 // of those that find out how far a flow gets, in one round trip (train)
)

// OnTrial is the credit of a flow that nothing is known of where others are cut: nothing goes on it but what measures it.
const OnTrial = 1

// saves says that no more than has gone (out) goes on the flow only to measure it. It is cut soon; or, on trial, it may be, and
// the first word of what came by it is still on its way: a hundred datagrams a second would leave no room for that where the way
// is long.
func (f *flow) saves(out uint64) bool { return f.credit.Load() > OnTrial || f.stalls(out) }

// train is out and what goes at once on a path's flow that is on trial: as many datagrams as it lacks, the last with a question, so that one
// round trip says whether it goes on past where others are cut; then as many as were lost.
func (l *Link) train(out [][]byte, path uint8) [][]byte {
	for n := l.lacks(path); n > 0; n-- {
		if n > 1 {
			out = append(out, l.HereOn(path))
		} else {
			out = append(out, l.KeepaliveOn(path))
		}
	}
	return out
}

// lacks is how many datagrams have still to get through on it for that (Mark), 0 while the word of the last ones is on its way.
func (l *Link) lacks(path uint8) int {
	f := &l.paths[path].flow
	if f.credit.Load() != OnTrial || !f.marked.Load() {
		return 0
	}
	in, _ := l.cameOn(path)
	out := l.sess.Sealed(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.settled || f.told < f.upTo {
		return 0
	}
	n := min(f.mark-int(f.carried(in)), trainMost)
	f.upTo = out + uint64(max(n, 0))
	return n
}

// stalls says that, of a flow on trial, for want of that first word: it is asked for, for what it is of may be lost.
func (f *flow) stalls(out uint64) bool {
	if f.credit.Load() != OnTrial {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.settled && out-f.out >= creditKept
}

// Spends is how many datagrams an end sends on a flow with so much credit, of what it has a choice to send.
func Spends(credit int) int { return max((credit-max(credit/5, creditKept))/2, 1) }

// flowTold takes how many of this end's packets had come to the peer by the path when that with counter ctr did.
func (l *Link) flowTold(path uint8, ctr, packets uint64) {
	f := &l.paths[path].flow
	f.mu.Lock()
	f.has, f.told = max(f.has, packets), max(f.told, ctr+1)
	settles := !f.settled && ctr >= f.out
	if settles {
		f.had, f.settled = max(f.had, packets-min(packets, ctr-f.out+1)), true // some had not been told of
	}
	f.mu.Unlock()
	if f.marked.Load() {
		l.watermark(path)
	}
	if f.credit.Load() == OnTrial && (settles || f.marked.Load()) {
		l.By(time.Now()) // what measures it may go on (saves, train)
	}
}

// cameOn is how many of the peer's packets have come by the path, and of how many that went, by their numbers.
func (l *Link) cameOn(path uint8) (in, of uint64) {
	l.rmu.Lock()
	defer l.rmu.Unlock()
	p := l.paths[path]
	if p.pkts > 0 {
		of = crypto.ParseCounter(p.high).Number + 1
	}
	return p.pkts, of
}

// flowBegins opens an epoch: the path has another flow from now on. What was asked about the one before the last (AskCut) nobody
// needs to know any more.
func (l *Link) flowBegins(path uint8) {
	f, out := &l.paths[path].flow, l.sess.Sealed(path)
	in, of := l.cameOn(path)
	l.after[path].Store(nil)
	f.mu.Lock()
	f.prior, f.came, f.sure = f.had, in-f.in, f.settled
	f.out, f.in, f.of, f.had, f.settled = out, in, of, f.has, out == 0 // before the first of all the peer had none
	f.mu.Unlock()
	l.ps.send[path].young.Store(l.young > 0)
	l.rmu.Lock()
	ended := l.paths[path].in.Skip()
	l.rmu.Unlock()
	if ended {
		l.paths[path].est.SkipOutage()
	}
	if f.credit.Load() > 0 {
		l.lend(path)
	}
}

// lend has the path's account take no more than this end's share of the flow's credit.
func (l *Link) lend(path uint8) {
	f, n := &l.paths[path].flow, 0
	if credit := int(f.credit.Load()); credit > 0 {
		n = Spends(credit)
	}
	f.mu.Lock()
	l.paths[path].est.Lend(f.out, n)
	f.mu.Unlock()
	l.doorbell()
}

// Credit says how many datagrams a flow of the path carries, both ways together, 0 for any number. The peer is told.
func (l *Link) Credit(path uint8, credit int) {
	if credit = min(credit, creditMost); l.paths[path].flow.credit.Swap(int32(credit)) == int32(credit) {
		return
	}
	l.lend(path)
	if !l.Has(crypto.CapCredit) {
		return
	}
	var v []byte
	for i, p := range l.paths {
		if n := p.flow.credit.Load(); n > 0 {
			v = binary.BigEndian.AppendUint16(append(v, uint8(i)), uint16(n))
		}
	}
	l.declare(frame.FieldCredit, v)
}

// credited takes what the peer says of that.
func (l *Link) credited(v []byte) {
	var credit [crypto.MaxPaths]int32
	for ; len(v) >= 3; v = v[3:] {
		if v[0] < crypto.MaxPaths {
			credit[v[0]] = int32(binary.BigEndian.Uint16(v[1:]))
		}
	}
	for i, n := range credit {
		if l.paths[i].flow.credit.Swap(n) != n {
			l.lend(uint8(i))
		}
	}
}

// Mark has PathNews tell once n datagrams have gone on the path's flow one way or the other, or, through, have got through on
// it, both ways together (FlowDue). 0: never.
func (l *Link) Mark(path uint8, n int, through bool) {
	f := &l.paths[path].flow
	f.mu.Lock()
	defer f.mu.Unlock()
	l.flowsDue.And(^(uint32(1) << path)) // ahead of the mark: who comes to that at once rings the doorbell, and this would have taken it back
	f.mark, f.through = n, through
	f.marked.Store(n > 0)
}

// watermark looks whether the path's flow has come to its mark.
func (l *Link) watermark(path uint8) {
	f, out := &l.paths[path].flow, l.sess.Sealed(path)
	in, of := l.cameOn(path)
	f.mu.Lock()
	n := f.carried(in)
	if !f.through { // what was lost on the way counts too
		n = max(of-f.of, out-f.out)
	}
	due := f.mark > 0 && n >= uint64(f.mark)
	if due {
		f.mark = 0
		f.marked.Store(false)
		l.flowsDue.Or(1 << path)
	}
	f.mu.Unlock()
	if due {
		l.ps.news.Tell()
	}
}

// FlowDue reports, once, that the path's flow has come to its mark.
func (l *Link) FlowDue(path uint8) bool {
	bit := uint32(1) << path
	return l.flowsDue.Load()&bit != 0 && l.flowsDue.And(^bit)&bit != 0
}

// Carried is how many datagrams have got through on the path's flow.
func (l *Link) Carried(path uint8) int {
	f := &l.paths[path].flow
	in, _ := l.cameOn(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	return int(f.carried(in))
}

// unproven says that no flow has come past where networks that cut them soon do so (Young) since this end sends from where it does, and that it is
// not known either how many datagrams one carries.
func (l *Link) unproven() bool {
	if l.proven.Load() {
		return false
	}
	for i := range l.paths {
		if l.paths[i].flow.credit.Load() > 0 || l.Carried(uint8(i)) >= l.soon {
			l.proven.Store(true)
			return false
		}
	}
	return true
}

// unsure says that what goes on the path now is to ask for an answer: that is not known yet, and nothing is asked there. When what comes stops for
// good at the end that only listens, it has nothing on its way that an answer could be missed for: a page of which the beginning had come
// stood for half a minute. So its acknowledgements ask, and nothing goes for that which would not have gone.
func (l *Link) unsure(path uint8) bool {
	if !l.unproven() {
		return false
	}
	l.ps.mu.Lock()
	defer l.ps.mu.Unlock()
	return l.ps.send[path].asked == 0
}

// carried is that, of the peer's so many having come by the path. What it says of this end's is of the flow before, too, until it
// is settled.
func (f *flow) carried(in uint64) uint64 {
	if in -= f.in; f.settled {
		in += f.has - min(f.had, f.has)
	}
	return in
}

// CarriedBeside is the most that the flow of another path has, of those that take what traffic there is and are not known to
// be cut soon.
func (l *Link) CarriedBeside(path uint8) (most int) {
	ps, now := &l.ps, time.Now()
	apart, alone := ps.apart.Load()-1, ps.alone.Load()
	for i, p := range l.paths {
		if i == int(path) || (int32(i) == apart) != alone || p.flow.credit.Load() > 0 {
			continue
		}
		ps.mu.Lock()
		goes := ps.send[i].open && !ps.deadLocked(i, now)
		ps.mu.Unlock()
		if goes {
			most = max(most, l.Carried(uint8(i)))
		}
	}
	return most
}

// FlowSilent reports whether nothing that goes on the path arrives any more, by whatever way others do: chance
// alone would have it so one time in a hundred, which is enough to open another flow.
func (l *Link) FlowSilent(path uint8) bool {
	ps, now := &l.ps, time.Now()
	ps.mu.Lock()
	_, ok := ps.send[path].silentLocked(now, doubted)
	ps.mu.Unlock()
	if ok {
		return true
	}
	at, enough := l.squelch(path)
	return enough && !now.Before(at)
}

// Young has a flow that has carried fewer than n datagrams found silent by what the peer should have answered on it, and not only by
// questions that are put one after another: it may be cut any moment, and where the way is long those took four seconds. Those that are cut
// soon are so before they have carried soon of them. Set before use.
func (l *Link) Young(n, soon int) {
	l.young, l.soon = n, soon
	for i := range l.ps.send {
		l.ps.send[i].young.Store(true)
	}
}

// squelch looks at what went on the path's flow, if that is young, since the last report there, and is answered at once by a peer that
// hears it: whether there are as many moments of it as questions would have to be, and until when the last answer may come. Zero: there
// is nothing.
func (l *Link) squelch(path uint8) (at time.Time, enough bool) {
	s := &l.ps.send[path]
	if !s.young.Load() {
		return at, false
	}
	if l.Carried(path) >= l.young {
		s.young.Store(false)
		return at, false
	}
	f := &l.paths[path].flow
	f.mu.Lock()
	from := f.out
	f.mu.Unlock()
	need := max(questions(l.waysOf(path)), doubtLeast)
	n, first, last := l.paths[path].est.Outstanding(from, need)
	if n == 0 {
		return at, false
	}
	if heard := time.Unix(0, s.reportedAt.Load()); heard.After(last) {
		last = heard // what waits in a queue is answered late, and one after the other
	}
	_, wait := l.questionTerms(int(path))
	if at = last.Add(wait + answersIn); at.Before(first.Add(doubtAfter)) {
		at = first.Add(doubtAfter)
	}
	return at, n == need
}

// FlowOver says that what goes on path from the next datagram on goes by another flow, the one it had having fallen
// silent.
func (l *Link) FlowOver(path uint8) {
	ps := &l.ps
	ps.mu.Lock()
	s := &ps.send[path]
	s.asked, s.dead, s.mute = 0, false, false
	s.unackedSince.Store(0)
	s.dueFrom.Store(0)
	ps.mu.Unlock()
	if bit := uint32(1) << path; ps.timed.Load()&^bit != 0 {
		ps.timed.And(^bit) // what streams have on their way there goes by the others
	}
	l.paths[path].est.SkipOutage()
}

// AskCut returns a datagram that goes first on a path's new flow, and finds out whether the one before was cut, from a peer
// that has crypto.CapProbed: it was, if of asked, which went there at the same moment, none has come. An outage takes from
// both. told is called once that is known, with how many datagrams that one had carried, 0 if the peer never said what came by
// it, or can be no more, as if it was not; and not at all if the path has gone on by yet another.
func (l *Link) AskCut(path uint8, asked [][]byte, told func(carried int, cut bool)) []byte {
	return l.AskAfter(asked, func(came, known bool) {
		f, n := &l.paths[path].flow, 0
		f.mu.Lock()
		if f.sure {
			n = int(f.came + f.had - min(f.prior, f.had))
		}
		f.mu.Unlock()
		told(n, known && !came)
		l.ps.news.Tell()
	})
}

// doorbell tells those who wait on an account (OnReport) that more may go.
func (l *Link) doorbell() {
	if fs := l.onReport.Load(); fs != nil {
		for _, f := range *fs {
			(*f)()
		}
	}
}
