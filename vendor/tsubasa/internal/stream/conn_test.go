// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	mrand "math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/internal/cc"
)

// simLink is one direction of an emulated path: a rate it serialises packets
// at, a queue that drops what would wait longer than queueLimit, a one-way
// delay, random loss, and a hook to drop chosen packets. Packets arrive in the
// order they were sent, as on a path that does not reorder.
// bottleneck is a line that several links send over, one queue for all.
type bottleneck struct {
	mu       sync.Mutex
	nextFree time.Time
	// How long packets waited in its queue: all of them together, the
	// longest, and how many they were.
	sum, max time.Duration
	n        int
}

type simLink struct {
	line       *bottleneck // the line its packets share with those of other links, if they do
	once       sync.Once
	fifo       chan *timedPacket
	ended      chan struct{} // closed when run has returned
	mu         sync.Mutex
	rate       float64 // bytes per second; 0: no limit
	delay      time.Duration
	loss       float64
	queueLimit time.Duration
	// Loss that comes in spells, when spell is set: loss of all, taken at
	// spellLoss for spells of that length on average, and none between them.
	spell     time.Duration
	spellLoss float64
	spellOn   bool
	spellTurn time.Time
	// The queue that other traffic makes on the way, when others is set: up
	// to so long, going from one length to another every half second or so.
	others                 time.Duration
	othersFrom, othersTo   time.Duration
	othersAt, othersTurnAt time.Time
	rng                    *mrand.Rand
	nextFree               time.Time
	drop                   func(p []byte) bool
	watch                  func(p []byte, lost bool) // told of each packet and whether loss or drop took it
	deliver                func([]byte)
	sent, lost             int
	// slowShare of the packets take a second path, slowExtra longer than the
	// first: reordering, as packets spread over source ports would see.
	slowShare float64
	slowExtra time.Duration
	// hold, when set, keeps a packet back this much longer than the path would.
	hold func(p []byte) time.Duration
	// A limiter that queues nothing, when policeRate is set: tokens gather at
	// policeRate up to policeBurst bytes, and a packet with no tokens for it
	// is dropped.
	policeRate, policeBurst float64
	tokens                  float64
	tokensAt                time.Time
	policed                 int
	// The tunnel under the connections (way_test.go): this direction, and
	// the other, whose reports this one's packets take along.
	way, back *way
	backs     []*way // with several paths: every one's, for a packet takes along the reports of all
}

func (l *simLink) send(_ uint8, p []byte, filler bool) error {
	sentAt := time.Now()
	tp := &timedPacket{p: append([]byte(nil), p...), ctr: l.way.sent(len(p), sentAt, filler), report: l.back.report(sentAt)}
	for _, w := range l.backs {
		if a := w.report(sentAt); a != nil {
			tp.others = append(tp.others, wayReport{w, *a})
		}
	}
	l.mu.Lock()
	l.sent++
	lost := l.lose(sentAt) || (l.drop != nil && l.drop(p))
	if l.watch != nil {
		l.watch(p, lost)
	}
	if lost {
		l.lost++
		l.mu.Unlock()
		return nil
	}
	now := time.Now()
	if l.policeRate > 0 {
		if l.tokensAt.IsZero() {
			l.tokens = l.policeBurst
		} else {
			l.tokens = min(l.policeBurst, l.tokens+now.Sub(l.tokensAt).Seconds()*l.policeRate)
		}
		l.tokensAt = now
		if l.tokens < float64(len(p)) {
			l.lost++
			l.policed++
			l.mu.Unlock()
			return nil
		}
		l.tokens -= float64(len(p))
	}
	start := now
	if l.line != nil {
		l.line.mu.Lock()
		defer l.line.mu.Unlock()
		l.nextFree = l.line.nextFree
	}
	if l.nextFree.After(start) {
		start = l.nextFree
	}
	if l.line != nil {
		l.line.sum, l.line.max, l.line.n = l.line.sum+start.Sub(now), max(l.line.max, start.Sub(now)), l.line.n+1
	}
	if l.queueLimit > 0 && start.Sub(now) > l.queueLimit {
		l.lost++
		l.mu.Unlock()
		return nil
	}
	if l.rate > 0 {
		start = start.Add(time.Duration(float64(len(p)) / l.rate * float64(time.Second)))
	}
	l.nextFree = start
	if l.line != nil {
		l.line.nextFree = start
	}
	arrive := start.Add(l.delay + l.queueOfOthers(now))
	// Under the lock still: a test sets hold and the slow share under it.
	extra := time.Duration(0)
	if l.hold != nil {
		extra = l.hold(p)
	}
	if extra == 0 && l.slowShare > 0 && l.rng.Float64() < l.slowShare {
		extra = l.slowExtra
	}
	l.mu.Unlock()
	tp.arrive = arrive
	if extra > 0 {
		time.AfterFunc(time.Until(arrive.Add(extra)), func() { l.arrived(tp) })
		return nil
	}
	l.once.Do(func() {
		l.fifo, l.ended = make(chan *timedPacket, 1<<16), make(chan struct{})
		go l.run()
	})
	l.fifo <- tp
	return nil
}

type timedPacket struct {
	p      []byte
	arrive time.Time
	ctr    uint64
	report *cc.Ack // of the other direction, as the far end's tunnel sent it along
	others []wayReport
}

type wayReport struct {
	of *way
	cc.Ack
}

// arrived is a packet at the far end: its tunnel counts it and takes the
// report that came with it, then the connection has the packet.
// lose says whether the path loses a packet sent at now.
func (l *simLink) lose(now time.Time) bool {
	if l.spell == 0 {
		return l.rng.Float64() < l.loss
	}
	if l.spellTurn.IsZero() {
		l.spellTurn = now
	}
	for !now.Before(l.spellTurn) {
		l.spellOn = !l.spellOn
		mean := float64(l.spell)
		if !l.spellOn {
			mean *= l.spellLoss/l.loss - 1
		}
		l.spellTurn = l.spellTurn.Add(time.Duration(l.rng.ExpFloat64() * mean))
	}
	return l.spellOn && l.rng.Float64() < l.spellLoss
}

// queueOfOthers is how long the queue is at now that other traffic has made.
func (l *simLink) queueOfOthers(now time.Time) time.Duration {
	if l.others == 0 {
		return 0
	}
	for l.othersAt.IsZero() || !now.Before(l.othersTurnAt) {
		at := l.othersTurnAt
		if l.othersAt.IsZero() {
			at = now
		}
		l.othersFrom, l.othersTo = l.othersTo, time.Duration(l.rng.Float64()*float64(l.others))
		l.othersAt, l.othersTurnAt = at, at.Add(time.Duration((0.2+0.6*l.rng.Float64())*float64(time.Second)))
	}
	part := float64(now.Sub(l.othersAt)) / float64(l.othersTurnAt.Sub(l.othersAt))
	return l.othersFrom + time.Duration(part*float64(l.othersTo-l.othersFrom))
}

func (l *simLink) arrived(tp *timedPacket) {
	now := time.Now()
	l.way.arrived(tp.ctr, len(tp.p), now)
	if tp.report != nil {
		l.back.est.OnAck(*tp.report, now)
	}
	for _, r := range tp.others {
		r.of.est.OnAck(r.Ack, now)
	}
	l.mu.Lock()
	deliver := l.deliver
	l.mu.Unlock()
	deliver(tp.p)
}

// over closes both ends of a connection and waits until they have said so.
func over(cl, sv *Conn) {
	cl.Close()
	sv.Close()
	<-cl.Ended()
	<-sv.Ended()
}

// stop ends the delivery once nothing sends any more: for a test that waits
// for its goroutines to end (a bubble of testing/synctest).
func (l *simLink) stop() {
	l.once.Do(func() {})
	if l.fifo != nil {
		close(l.fifo)
		<-l.ended
	}
}

// run delivers in order, each packet at its time (or as soon after as the
// clock allows: what is due together goes together).
func (l *simLink) run() {
	defer close(l.ended)
	for tp := range l.fifo {
		if d := time.Until(tp.arrive); d > 0 {
			time.Sleep(d)
		}
		l.arrived(tp)
	}
}

type pathSpec struct {
	rate       float64
	delay      time.Duration
	loss       float64
	queueLimit time.Duration
}

// onPacket is onPacketOn of a connection with one path.
func (c *Conn) onPacket(p []byte, now time.Time) bool { return c.onPacketOn(0, p, now) }

// sendNext sends the next packet, whatever the window says.
func sendNext(c *Conn, now time.Time, size int) (sent, eliciting bool) {
	c.first(size, now)
	return c.sendPacket(now, size, true)
}

// fresh is what c publishes at the end of a turn of its loop that ends after
// the call, so it counts all that had happened by then. Stats is what the
// loop published at the end of its last turn, and a reader the turn woke with
// data can get there first: on a slow machine it read the turn before's.
func fresh(t testing.TB, c *Conn) Stats {
	t.Helper()
	turns := func(st Stats) uint64 { return st.Turns[0] + st.Turns[1] + st.Turns[2] }
	before := turns(c.Stats())
	select {
	case c.wake <- struct{}{}:
	default:
	}
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(time.Millisecond) {
		if st := c.Stats(); turns(st) > before {
			return st
		}
	}
	t.Fatal("the connection's loop took no turn in 5 s")
	return Stats{}
}

// pair connects a client and a server over two simLinks.
func pair(t testing.TB, p pathSpec, mut func(*Config)) (*Conn, *Conn, *simLink, *simLink) {
	t.Helper()
	up := &simLink{rate: p.rate, delay: p.delay, loss: p.loss, queueLimit: p.queueLimit, rng: mrand.New(mrand.NewSource(1))}
	down := &simLink{rate: p.rate, delay: p.delay, loss: p.loss, queueLimit: p.queueLimit, rng: mrand.New(mrand.NewSource(2))}
	up.way, down.way = newWay(), newWay()
	up.back, down.back = down.way, up.way
	yes := func() bool { return true }
	ccfg := Config{Client: true, Send: up.send, MaxPacket: func() int { return 1300 }, Reads312: yes}
	scfg := Config{Client: false, Send: down.send, MaxPacket: func() int { return 1300 }, Reads312: yes}
	up.way.config(&ccfg, down.way)
	down.way.config(&scfg, up.way)
	if mut != nil {
		mut(&ccfg)
		mut(&scfg)
	}
	cl, sv := New(ccfg), New(scfg)
	up.deliver, down.deliver = sv.Receive, cl.Receive
	t.Cleanup(func() { cl.Close(); sv.Close() })
	return cl, sv, up, down
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func accept(t *testing.T, c *Conn, within time.Duration) *Stream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	s, err := c.Accept(ctx)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	return s
}

// timedAttempts is how often, at most, a measurement that depends on the
// machine keeping time is tried.
const timedAttempts = 3

// timed runs a measurement of a simulated path. The paths here run in real
// time: on a machine that is busy, or a small one shared with others, a path
// delivers late what it was to deliver on time, and a rate or a count comes
// out wrong for that reason alone. attempt says what it found wrong, or
// nothing. The test passes once need attempts of timedAttempts have found
// nothing, and fails, with what the others found, when that many no longer
// can.
//
// need is 1 where the fault a test is for shows at every attempt, and 2
// where a faulty build gets through an attempt now and then: tried with the
// faults named at each test.
func timed(t *testing.T, need int, attempt func() string) {
	t.Helper()
	var found []string
	passed := 0
	for i := 0; i < timedAttempts && passed+timedAttempts-i >= need; i++ {
		why := attempt()
		if why != "" {
			found = append(found, why)
			continue
		}
		if passed++; passed == need {
			if len(found) > 0 {
				t.Logf("%d of %d attempts passed; the others: %s", passed, i+1, strings.Join(found, "; "))
			}
			return
		}
	}
	t.Fatalf("%d of %d attempts passed, %d needed: %s", passed, passed+len(found), need, strings.Join(found, "; "))
}

// A bulk transfer over a lossy, rate-limited path arrives whole and keeps most
// of the rate: random loss must not slow the sender down.
func TestBulkTransferUnderLossKeepsTheRate(t *testing.T) {
	const size = 6 << 20
	rate := 20e6 / 8 // 20 Mbit/s
	cl, sv, up, down := pair(t, pathSpec{rate: rate, delay: 50 * time.Millisecond, loss: 0.05, queueLimit: 100 * time.Millisecond}, nil)
	data := randomBytes(size)
	st, err := cl.Open("bulk.test:80")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = st.Write(data)
		_ = st.CloseWrite()
	}()
	ss := accept(t, sv, 5*time.Second)
	if ss.Addr() != "bulk.test:80" {
		t.Fatalf("addr %q", ss.Addr())
	}
	start := time.Now()
	got, err := io.ReadAll(ss)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("data differs: got %d bytes", len(got))
	}
	mbps := float64(size) * 8 / took.Seconds() / 1e6
	up.mu.Lock()
	down.mu.Lock()
	t.Logf("%d MB in %v: %.1f Mbit/s of 20; up lost %d/%d, down lost %d/%d; %+v",
		size>>20, took.Round(time.Millisecond), mbps, up.lost, up.sent, down.lost, down.sent, cl.Stats())
	down.mu.Unlock()
	up.mu.Unlock()
	if mbps < 0.6*20 {
		t.Fatalf("%.1f Mbit/s is under 60%% of the path's 20", mbps)
	}
}

// Many streams at once, both ways: every byte comes back as it went.
func TestManyStreamsEchoBothWays(t *testing.T) {
	cl, sv, _, _ := pair(t, pathSpec{rate: 50e6 / 8, delay: 20 * time.Millisecond, loss: 0.03, queueLimit: 50 * time.Millisecond}, nil)
	go func() {
		for {
			s, err := sv.Accept(context.Background())
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(s, s)
				_ = s.CloseWrite()
			}()
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data := randomBytes(mrand.Intn(300 << 10))
			s, err := cl.Open("echo.test:7")
			if err != nil {
				errs <- err
				return
			}
			go func() {
				_, _ = s.Write(data)
				_ = s.CloseWrite()
			}()
			got, err := io.ReadAll(s)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, data) {
				errs <- errors.New("echo differs")
			}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		dump(t, "client", cl)
		dump(t, "server", sv)
		t.Fatal("echoes did not finish in 30 s")
	}
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// What the opener writes at once reaches the far end in one trip, with the
// address: nothing waits for an answer first.
func TestOpenAndFirstBytesTakeOneTrip(t *testing.T) {
	const oneWay = 100 * time.Millisecond
	cl, sv, _, _ := pair(t, pathSpec{delay: oneWay}, nil)
	start := time.Now()
	s, err := cl.Open("example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	ss := accept(t, sv, 2*time.Second)
	buf := make([]byte, 5)
	if _, err := io.ReadFull(ss, buf); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	if string(buf) != "hello" || ss.Addr() != "example.com:443" {
		t.Fatalf("got %q for %q", buf, ss.Addr())
	}
	if took > oneWay+60*time.Millisecond {
		t.Fatalf("first bytes took %v over a %v one-way path", took, oneWay)
	}
}

func TestResetReachesThePeer(t *testing.T) {
	cl, sv, _, _ := pair(t, pathSpec{delay: 10 * time.Millisecond, loss: 0.1}, nil)
	s, _ := cl.Open("x:1")
	_, _ = s.Write([]byte("abc"))
	ss := accept(t, sv, 2*time.Second)
	buf := make([]byte, 3)
	if _, err := io.ReadFull(ss, buf); err != nil {
		t.Fatal(err)
	}
	s.Reset(9)
	_ = ss.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := ss.Read(buf); !errors.Is(err, ErrReset) {
		t.Fatalf("read after the peer's reset: %v", err)
	}
}

// A reader that stops holds the writer back at the window; once it reads, all of it comes.
func TestFlowControlHoldsAndReleases(t *testing.T) {
	small := func(c *Config) { c.StreamWindow, c.ConnWindow, c.SendBuffer = 64<<10, 256<<10, 64<<10 }
	cl, sv, _, _ := pair(t, pathSpec{delay: 5 * time.Millisecond}, small)
	data := randomBytes(1 << 20)
	s, _ := cl.Open("x:1")
	wrote := make(chan int, 1)
	go func() {
		n, _ := s.Write(data)
		_ = s.CloseWrite()
		wrote <- n
	}()
	ss := accept(t, sv, 2*time.Second)
	select {
	case n := <-wrote:
		t.Fatalf("the writer finished (%d bytes) though nothing was read", n)
	case <-time.After(500 * time.Millisecond):
	}
	got, err := io.ReadAll(ss)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
	if n := <-wrote; n != len(data) {
		t.Fatalf("wrote %d", n)
	}
}

// dump logs a connection's streams, for a test that stalls.
func dump(t *testing.T, name string, c *Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Logf("%s: inflight %d cwnd %d unacked %d ctrl %d connSent %d connPeerMax %d probes %d pto %d",
		name, c.pv.InFlight, c.pv.Window, len(c.unacked), len(c.ctrl), c.connSent, c.connPeerMax, c.probesDue, c.ptoCount)
	for id, s := range c.streams {
		s.mu.Lock()
		t.Logf("  %s stream %d local %v addr %q: sent %d (%d not yet there) buf %d wclosed %v finSent %v finAcked %v peerMax %d open %v/%v | recv next %d high %d max %d fin %v/%d segs %d readBuf %d consumed %d err %v",
			name, id, s.local, s.addr, s.sendNext, s.unacked, s.sendQ.len(), s.writeClosed, s.finSent, s.finAcked, s.peerMax, s.openSent, s.openAcked,
			s.recvNext, s.recvHigh, s.recvMax, s.finRecv, s.recvFinOff, len(s.segs), s.readQ.len(), s.consumed, s.err)
		s.mu.Unlock()
	}
}

// What the streams have to send is seen whenever it is asked for: also once they were all gone
// over in vain, before the loop has heard of what is new and after, and where credit has run out.
func TestWhatAStreamOwesIsSeen(t *testing.T) {
	c := newConn(Config{Client: true, Send: func(uint8, []byte, bool) error { return nil }})
	s, err := c.Open("x:1")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		what             string
		do               func()
		unsent, sendable bool
	}{
		{"its opening", func() {}, false, true},
		{"nothing", func() { c.fillStream(s, nil, 1200, nil) }, false, false},
		{"bytes beyond the credit", func() { c.connPeerMax = 0; _, _ = s.Write([]byte("a")) }, true, false},
		{"bytes, and credit", func() { c.onFrames([]frame{{typ: fMaxData, max: 1024}}, time.Now()) }, true, true},
		{"nothing again", func() { c.fillStream(s, nil, 1200, nil) }, false, false},
		{"its end", func() { _ = s.CloseWrite() }, false, true},
		{"nothing at last", func() { c.fillStream(s, nil, 1200, nil) }, false, false},
	} {
		step.do()
		for _, heard := range []bool{false, true} { // whether the loop has
			for range 2 {
				if u, w := c.hasUnsent(), c.wantSend(); u != step.unsent || w != step.sendable {
					t.Fatalf("it owes %s, and unsent is %v and sendable %v (the loop has heard: %v)", step.what, u, w, heard)
				}
			}
			select {
			case <-c.wake:
				c.still = false // as the loop has it
			default:
			}
		}
		if c.hasUnsent(); c.still == (step.unsent || step.sendable) {
			t.Fatalf("it owes %s, and that nobody owes anything is taken for %v", step.what, c.still)
		}
	}
}

// A stream that comes when another is over is seen at the next turn, and the other no more.
func TestAStreamInTheRowOfOneThatIsOver(t *testing.T) {
	c := newConn(Config{Send: func(uint8, []byte, bool) error { return nil }})
	now := time.Now()
	stays, goes := c.peerStream(1), c.peerStream(3)
	c.queueWindowUpdates(now)
	c.onFrames([]frame{{typ: fReset, id: goes.id}}, now)
	c.queueWindowUpdates(now)
	comes := c.peerStream(5)
	if _, err := comes.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	c.queueWindowUpdates(now)
	if len(c.ready) != 1 || c.ready[0] != comes || c.backlog != 1 {
		t.Fatalf("%d streams have something to send, of %d bytes: want the new one, and 1", len(c.ready), c.backlog)
	}
	if !slices.Equal(c.all, []*Stream{stays, comes}) || len(c.streams) != 2 {
		t.Fatalf("%d streams in the row and %d in the map, want the two that are open", len(c.all), len(c.streams))
	}
}

func TestReadyClearsResetStream(t *testing.T) {
	c, now := newConn(Config{}), time.Now()
	s := c.peerStream(1)
	if _, err := s.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	c.queueWindowUpdates(now)
	row := c.ready
	if len(row) != 1 || row[0] != s {
		t.Fatal("stream not ready")
	}
	c.onFrames([]frame{{typ: fReset, id: s.id}}, now)
	c.queueWindowUpdates(now)
	if len(c.ready) != 0 || row[0] != nil {
		t.Fatal("ready retained reset stream")
	}
}
