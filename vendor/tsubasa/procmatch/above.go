// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package procmatch

import "sync"

// life is when a process began, and which one started it.
type life struct {
	began  int64
	parent uint32
}

// line is what a process comes from (Above).
type line struct {
	began int64
	names []string
}

var above struct {
	sync.Mutex
	of map[uint32]line
}

const (
	maxAbove = 4096 // processes whose line is kept
	farthest = 64
)

// Above is the programs that a process comes from, by all that each is known by (Process.Is): the one that started it, the one
// that started that, and so on. One that has ended is known if something it started was asked about while it ran, and
// otherwise it and what is above it are not.
func Above(pid uint32) []string {
	l, ok := lifeOf(pid)
	if !ok {
		return nil
	}
	above.Lock()
	defer above.Unlock()
	if was, ok := above.of[pid]; ok && was.began == l.began {
		return was.names
	}
	now := line{began: l.began}
	for l.parent != 0 && len(now.names) < farthest {
		up, ok := lifeOf(l.parent)
		if !ok || up.began > l.began { // the number is another's by now
			break
		}
		p := processOf(l.parent)
		now.names = append(append(now.names, p.Name), called(p.Script)...)
		if was, ok := above.of[l.parent]; ok && was.began == up.began {
			now.names = append(now.names, was.names...)
			break
		}
		l = up
	}
	if above.of == nil || len(above.of) >= maxAbove {
		above.of = map[uint32]line{}
	}
	above.of[pid] = now
	return now.names
}
