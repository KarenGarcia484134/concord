// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math/bits"
	"sync"

	"github.com/AFK-in-RL/tsubasa/internal/near"
)

// byteQueue is a FIFO of bytes kept in fixed-size chunks. A slice that is
// appended at the back and cut at the front copies everything still in it
// whenever it outgrows its array: for a send buffer of megabytes, several
// bytes copied for every byte written. Here a byte is copied in and copied
// out, once each.
//
// What waited behind a gap goes in as it came (give).
type byteQueue struct {
	chunks []chunk
	head   int // bytes of chunks[0] already taken
	n      int
	run    int       // bytes pushed since the last was given
	done   []segment // given, and taken: whoever gave them has them back (Stream.backLocked)
}

// chunk is a pool's, full but for the last, which fills up, or a segment in the packet that brought it.
type chunk struct {
	pool *[]byte
	seg  segment
}

func (k *chunk) bytes() []byte {
	if k.pool != nil {
		return *k.pool
	}
	return k.seg.b
}

// A chunk is as long as what is in the queue, about, up to queueChunk: a request
// takes no more than it needs.
const (
	queueChunk = 32 << 10
	smallChunk = 4 << 10
)

var chunkPools [4]sync.Pool // of 4, 8, 16 and 32 kB

// poolOf is where chunks for n bytes come from and go, and how long they are.
func poolOf(n int) (*sync.Pool, int) {
	i := bits.Len(uint(max(min(n, queueChunk), smallChunk)-1) / smallChunk)
	return &chunkPools[i], smallChunk << i
}

func (q *byteQueue) letGo(k chunk) {
	if k.pool == nil {
		q.done = append(q.done, k.seg)
		return
	}
	pool, _ := poolOf(cap(*k.pool))
	*k.pool = (*k.pool)[:0]
	pool.Put(k.pool)
}

func (q *byteQueue) len() int { return q.n }

func (q *byteQueue) push(p []byte) {
	q.n += len(p)
	q.run += len(p)
	for len(p) > 0 {
		if k := len(q.chunks); k > 0 && q.chunks[k-1].pool != nil {
			last := q.chunks[k-1].pool
			if room := cap(*last) - len(*last); room > 0 {
				m := min(room, len(p))
				*last = append(*last, p[:m]...)
				p = p[m:]
				continue
			}
		}
		pool, size := poolOf(min(q.n, q.run))
		c, _ := pool.Get().(*[]byte)
		if c == nil {
			b := make([]byte, 0, size)
			c = &b
		}
		q.chunks = append(q.chunks, chunk{pool: c})
	}
}

// give is push of a segment, which stays where it is until it has been taken: where memory is short (Config.Room). All
// that had waited behind a gap was copied when it closed, and there twice for a moment, 14 MB more in a few milliseconds,
// which a phone's system ends a VPN for. Elsewhere it is copied: read from where each packet lies it takes a tenth more
// of the processor.
func (q *byteQueue) give(sg segment) {
	q.n += len(sg.b)
	q.run = 0
	q.chunks = append(q.chunks, chunk{seg: sg})
}

// appendAt appends n bytes starting off bytes from the front to dst.
func (q *byteQueue) appendAt(dst []byte, off, n int) []byte {
	off += q.head
	for i := range q.chunks {
		if n == 0 {
			break
		}
		c := q.chunks[i].bytes()
		if off >= len(c) {
			off -= len(c)
			continue
		}
		m := min(len(c)-off, n)
		dst = append(dst, c[off:off+m]...)
		n -= m
		off = 0
	}
	return dst
}

// ahead has the processor fetch the n bytes at the front, which another
// core may have written.
func (q *byteQueue) ahead(n int) {
	if len(q.chunks) > 0 {
		c := q.chunks[0].bytes()[q.head:]
		near.Read(c[:min(n, len(c))])
	}
}

// discard drops n bytes from the front.
func (q *byteQueue) discard(n int) {
	if n > q.n {
		n = q.n
	}
	q.n -= n
	for n > 0 {
		c := q.chunks[0]
		left := len(c.bytes()) - q.head
		if n < left {
			q.head += n
			return
		}
		n -= left
		q.head = 0
		q.letGo(c)
		q.chunks[0] = chunk{}
		q.chunks = q.chunks[1:]
	}
	if q.n == 0 && len(q.chunks) > 0 && q.head == len(q.chunks[0].bytes()) {
		q.reset()
	}
}

// read moves up to len(p) bytes from the front into p.
func (q *byteQueue) read(p []byte) int {
	m := min(len(p), q.n)
	q.appendAt(p[:0], 0, m)
	q.discard(m)
	return m
}

// reset empties the queue, its chunks going back to the pool.
func (q *byteQueue) reset() {
	for _, c := range q.chunks {
		q.letGo(c)
	}
	q.chunks, q.head, q.n = nil, 0, 0
}
