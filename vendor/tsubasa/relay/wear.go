// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"time"

	"github.com/AFK-in-RL/tsubasa/link"
)

// wear is what a client goes by to let go of flows in use. There are networks that hold down each flow that has brought much:
// then every one that a session has comes to lose nearly all, while one that begins there brings what they did at first. So when
// all in use lose clearly more than the best did, one is drawn at once (explorer.tire). Whether it was they or the line shows
// by what it brings beside them: if that is most of all, they are held down, and those that are go one after another
// (explorer.again).
type wear struct {
	least [2]oneWay               // the least that one in use lost, out and back, since one was drawn in vain
	drawn bool                    // one is, and not judged yet,
	way   int                     // since all lost more this way
	holds bool                    // the last brought most
	path  uint8                   // it is this path's
	was   map[uint8]link.PathStat // how all stood when it was taken up; nil: it was not
	after time.Time               // when it is judged, or the next may be drawn
	vain  int                     // how many were drawn in vain, one after another
}

// oneWay is what a flow loses one way, the packets that rests on, whether these are enough to judge it by, and whether traffic
// goes that way on it.
type oneWay struct {
	loss, on        float64
	judged, carries bool
}

func waysOf(st link.PathStat) [2]oneWay {
	return [2]oneWay{{st.Loss, st.On, st.Judged, st.CarriesOut()}, {st.LossIn, st.InOn, st.InJudged, st.CarriesIn()}}
}

// over says that a, one in use this way, loses clearly more than the best did.
func (w *wear) over(way int, a oneWay) bool {
	best := w.least[way]
	return a.carries && a.judged && best.on > 0 && link.LessLoss(best.loss, best.on, a.loss, a.on)
}

// all is the way that every flow in use does; -1 for neither.
func (w *wear) all(stats []link.PathStat) int {
	var used, over [2]int
	for _, st := range stats {
		for way, now := range waysOf(st) {
			if best := &w.least[way]; now.carries && now.judged && (best.on == 0 || link.LessLoss(now.loss, now.on, best.loss, best.on)) {
				*best = now
			}
		}
	}
	for _, st := range stats {
		for way, now := range waysOf(st) {
			if now.carries {
				used[way]++
			}
			if w.over(way, now) {
				over[way]++
			}
		}
	}
	for way, n := range over {
		if n > 0 && n == used[way] {
			return way
		}
	}
	return -1
}

// most says that the one drawn has carried three quarters of all that went that way since it was taken up.
func (w *wear) most(stats []link.PathStat) bool {
	var mine, all uint64
	for _, st := range stats {
		was := w.was[st.ID]
		n := [2]uint64{st.Went - was.Went, st.Came - was.Came}[w.way]
		if all += n; st.ID == w.path {
			mine = n
		}
	}
	return w.was != nil && 4*mine > 3*all
}

// takenUp is told of a trial that was, and until when it is to show what it brings.
func (w *wear) takenUp(path uint8, stats []link.PathStat, until time.Time) {
	if !w.drawn {
		return
	}
	w.path, w.after, w.was = path, until, make(map[uint8]link.PathStat)
	for _, st := range stats {
		w.was[st.ID] = st
	}
}

// tire is one look at the flows for that. One that was drawn in vain has what they lose now be what a flow loses there, and it is
// longer until the next.
func (e *explorer) tire(stats []link.PathStat, now time.Time) {
	w := &e.wear
	switch way := w.all(stats); {
	case now.Before(w.after):
	case !w.drawn && way >= 0:
		w.drawn, w.way, w.was, e.next = true, way, nil, now
	case !w.drawn:
	case w.most(stats):
		w.drawn, w.holds, w.vain, e.draws = false, true, 0, 0 // there is more to find than there was
		e.next = now.Add(e.wait())
	default:
		w.drawn, w.holds, w.least = false, false, [2]oneWay{}
		w.all(stats)
		w.vain++
		w.after = now.Add(min(e.first<<min(w.vain, 4), e.most))
	}
}
