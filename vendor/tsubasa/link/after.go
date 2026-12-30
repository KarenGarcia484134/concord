// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	mrand "math/rand/v2"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
)

// after is a row of the scoreboard: packets that went, and are asked after (AskAfter).
type after struct {
	path uint8
	by   uint64    // the number of the PROBE behind them;
	of   [2]uint64 // of the 128 before it those that they are, the nearest the lowest bit
	told func(came bool)
}

// AskAfter returns a datagram, to go behind the sealed packets ws of one path, that has the peer say which
// of them have come (crypto.CapProbed). told is called with whether any has, once that is known.
func (l *Link) AskAfter(ws [][]byte, told func(came bool)) []byte {
	l.pmu.RLock()
	around := l.around()
	l.pmu.RUnlock()
	long := 100 + mrand.IntN(100)
	a := &after{path: crypto.Path(ws[0]), told: told}
	w, ctr := l.sealAs(nil, a.path, frame.BuildProbe(reachRun, uint16(long), long-around), frame.FlagWant, false, true, time.Now())
	a.by = crypto.ParseCounter(ctr).Number
	for _, w := range ws {
		if d := a.by - 1 - crypto.NumberBefore(w, a.by); d < 128 {
			a.of[d/64] |= 1 << (d % 64)
		}
	}
	l.after[a.path].Store(a)
	return w
}

// toldAfter takes a report of the packets of a path up to number n, of which the last 128 came or not.
func (l *Link) toldAfter(path uint8, n uint64, came [2]uint64) {
	a := l.after[path].Load()
	if a == nil || n-a.by > 63 || !l.after[path].CompareAndSwap(a, nil) { // before it, or long after
		return
	}
	d := n - a.by + 1 // the lowest bit of the one is so far ahead of the other's
	a.told((came[0]>>d|came[1]<<(64-d))&a.of[0] != 0 || came[1]>>d&a.of[1] != 0)
}
