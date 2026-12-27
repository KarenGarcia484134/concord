// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"fmt"
	"testing"
	"time"
)

func TestReapAfterRead(t *testing.T) {
	c := newConn(Config{})
	open, closing, reset := c.peerStream(1), c.peerStream(3), c.peerStream(5)
	c.onStreamData(closing, 0, []byte("abc"), true)
	closing.writeClosed, closing.finSent, closing.finAcked = true, true, true
	now := time.Now()
	c.onFrames([]frame{{typ: fReset, id: reset.id}}, now)
	candidates := c.queueWindowUpdates(now, []*Stream{open, closing, reset})
	if len(candidates) != 2 || candidates[0] != closing || candidates[1] != reset {
		t.Fatal("want the unread stream and the reset, not the open stream")
	}
	// The last read can come between the window update and reap.
	var buf [3]byte
	if n, err := closing.Read(buf[:]); err != nil || n != len(buf) {
		t.Fatalf("read %d: %v", n, err)
	}
	c.reap(candidates)
	if c.stream(open.id) != open || c.Streams() != 1 || c.theirs != 1 || c.connConsumedBase != 3 {
		t.Fatalf("streams %d, theirs %d, consumed %d", c.Streams(), c.theirs, c.connConsumedBase)
	}
	c.lateData(closing.id, 5)
	c.lateData(closing.id, 4)
	if c.connConsumedBase != 5 || c.connRecvd != 5 {
		t.Fatalf("late data: consumed %d, received %d", c.connConsumedBase, c.connRecvd)
	}
}

// Include the snapshot and the window pass. Streams with unread data need
// another look but stay open, so every turn sees the same set of streams.
func BenchmarkReapTurn(b *testing.B) {
	for _, tc := range []struct{ open, unread int }{{1, 0}, {64, 0}, {64, 8}, {64, 64}, {512, 0}} {
		b.Run(fmt.Sprintf("open=%d/unread=%d", tc.open, tc.unread), func(b *testing.B) {
			c := newConn(Config{MaxPacket: func() int { return 0 }})
			for i := 0; i < tc.open; i++ {
				s := c.peerStream(uint64(2*i + 1))
				if i < tc.unread {
					c.onStreamData(s, 0, []byte{1}, true)
					s.writeClosed, s.finSent, s.finAcked = true, true, true
				}
			}
			now := time.Now()
			b.ReportAllocs()
			for b.Loop() {
				c.sendAll(now)
			}
			if c.Streams() != tc.open {
				b.Fatal("reaped a stream with unread data")
			}
		})
	}
}
