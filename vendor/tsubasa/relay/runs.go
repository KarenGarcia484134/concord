// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"cmp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/obfs"
	"github.com/AFK-in-RL/tsubasa/link"
)

// Several datagrams at once.

// sealing is where a burst's datagrams are built, each in its place from the first byte on
// the wire to the last: sent, it is another burst's.
type sealing struct {
	room [][2048]byte
	ws   [][]byte
	of   *sync.Pool
}

// Who is sent a download says a packet at a time what has come of it, and takes no batch's room
// for that.
const fewSealed, mostSealed = 4, 64

var sealings [2]sync.Pool

// sealingFor is one for a burst of n datagrams, until done.
func sealingFor(n int) *sealing {
	of, size := &sealings[0], fewSealed
	if n > fewSealed {
		of, size = &sealings[1], mostSealed
	}
	if b, ok := of.Get().(*sealing); ok {
		return b
	}
	return &sealing{make([][2048]byte, size), make([][]byte, 0, size), of}
}

func (b *sealing) done() { b.of.Put(b) }

// wrapRoom is the most that any shaper puts ahead of a packet.
const wrapRoom = obfs.Overhead

// seal seals stream packets for a path of l, each behind wrapRoom bytes. err is why one was not.
func (b *sealing) seal(l *link.Link, path uint8, token uint32, pkts [][]byte, filler []bool) (ws [][]byte, err error) {
	ws = b.ws[:0]
	now := time.Now()
	for i, p := range pkts {
		w, e := l.AppendStream(b.beat(i), path, token, p, filler[i], now)
		if e != nil {
			err = cmp.Or(err, e)
			continue
		}
		ws = append(ws, w)
	}
	return ws, err
}

// beat is where the i-th of a burst begins, behind wrapRoom bytes.
func (b *sealing) beat(i int) []byte {
	if i < len(b.room) {
		return b.room[i][:wrapRoom]
	}
	return make([]byte, wrapRoom)
}

// joins is whether what this host is given as one message, to cut up, arrives (batchWriter). A card,
// or a filter in front of it, that knows nothing of such messages loses them, or sends them cut wrong,
// and nobody here is told. So the first is asked after, and datagrams go one by one until one has come.
type joins struct {
	state atomic.Int32
	mu    sync.Mutex
	next  time.Time // when another may be tried
	vain  int       // how many were in a row
}

const (
	joinsUnknown = iota
	joinsTrying
	joinsArrive
	joinsVanish

	joinsTries = 3 // in vain, and none is made any more
)

func (j *joins) arrive() bool {
	if j == nil {
		return true
	}
	s := j.state.Load()
	return s == joinsTrying || s == joinsArrive
}

// try has the batch ws, sealed for l, go joined if it is time to find out whether that arrives, and
// returns what is to go behind it then, before done is called.
func (j *joins) try(l *link.Link, ws [][]byte, logf func(string, ...any)) (ask []byte) {
	if j == nil || j.state.Load() != joinsUnknown || len(ws) < 2 || !l.Has(crypto.CapProbed) {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	if now.Before(j.next) {
		return nil
	}
	sealed := make([][]byte, len(ws))
	for i, w := range ws {
		sealed[i] = w[wrapRoom:]
	}
	for i, k := 0, 0; i < len(sealed); i = k {
		if k = eopOf(sealed, nil, i); k-i > 1 {
			j.next = now.Add(time.Second) // the answer may not come
			j.state.CompareAndSwap(joinsUnknown, joinsTrying)
			return l.AskAfter(sealed[i:k], func(came, known bool) {
				if known {
					j.told(came, logf)
				}
			})
		}
	}
	return nil
}

func (j *joins) done() {
	if j != nil {
		j.state.CompareAndSwap(joinsTrying, joinsUnknown)
	}
}

// anew forgets what is known: it goes by another card now.
func (j *joins) anew() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.next, j.vain = time.Time{}, 0
	j.state.Store(joinsUnknown)
}

func (j *joins) told(came bool, logf func(string, ...any)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if came {
		j.state.Store(joinsArrive)
		return
	}
	j.next = time.Time{}
	if j.vain++; j.vain == joinsTries && j.state.Swap(joinsVanish) != joinsVanish {
		logf("datagrams that this system sends several of at once do not arrive: each goes by itself")
	}
}

// runWire is a client's wire that takes several datagrams of one path at once, each behind
// wrapRoom bytes, which are its to write over.
type runWire interface{ writeRun(ws [][]byte) error }

func writeRun(w wireConn, ws [][]byte) (err error) {
	if r, ok := w.(runWire); ok {
		return r.writeRun(ws)
	}
	for _, p := range ws {
		_, e := w.Write(p[wrapRoom:])
		err = cmp.Or(err, e)
	}
	return err
}

func (m *multiWire) writeRun(ws [][]byte) error { return writeRun(m.wireFor(ws[0][wrapRoom:]), ws) }

func (f *lookFlow) writeRun(ws [][]byte) (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.goes(); err != nil {
		return err
	}
	c := f.cur.Load()
	if c.hello == nil {
		return c.shapedWire.writeRun(ws)
	}
	for _, p := range ws {
		err = cmp.Or(err, f.put(p[wrapRoom:]))
	}
	return err
}

func (w *shapedWire) writeRun(ws [][]byte) error { return writeWrapped(w.c, w.s, ws) }
func (w plainWire) writeRun(ws [][]byte) error   { return writeWrapped(w.c, unwrapped{}, ws) }

func writeWrapped(c wireConn, s wireShaper, ws [][]byte) (err error) {
	for i, p := range ws {
		ws[i] = s.WrapIn(p, wrapRoom)
	}
	if c, ok := c.(interface{ writeAll([][]byte) bool }); ok && c.writeAll(ws) {
		return nil
	}
	for _, p := range ws {
		_, e := c.Write(p)
		err = cmp.Or(err, e)
	}
	return err
}

// writeAll writes datagrams with as few system calls as the system takes them in, and says whether
// they went. (An error may be of one that went before: sock.Write.)
func (s sock) writeAll(ds [][]byte) bool {
	if s.runs == nil || len(ds) == 1 {
		return false
	}
	s.runs.mu.Lock()
	defer s.runs.mu.Unlock()
	return s.runs.w.write(ds, nil, false) == nil
}

// sockRuns is what a client's socket writes several datagrams by.
type sockRuns struct {
	mu sync.Mutex
	w  *batchWriter
}
