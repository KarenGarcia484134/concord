// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"math"
	"time"

	"github.com/AFK-in-RL/tsubasa/memory"
)

// keepRoom gives up, after each collection of garbage until stop, sessions that are at rest,
// and with none left the stream connection whose client has answered nothing for the longest,
// while more than half of the memory the process may have is in use. Past that half garbage has less room than it
// takes, and the collector runs the more often, at the cost of everyone who is there.
// Where there is room the client is waited for (keptFor): it may be back, and what it
// had under way goes on, 40 MB of a download on a path of 240 ms.
func (s *Server) keepRoom() (stop func()) {
	if memory.Limit() == math.MaxInt64 {
		return func() {}
	}
	return memory.EachCollection(s.makeRoom)
}

func (s *Server) makeRoom() {
	used, almostFull := memory.Live(), uint64(memory.Limit())/2
	if used <= almostFull {
		return
	}
	if s.forgetResting() > 0 {
		s.cfg.logf("memory was short (%d MB in use)", used>>20)
		return
	}
	if st := s.longestGone(); st != nil {
		s.cfg.logf("memory is short (%d MB in use): the streams of session %d, whose client answers nothing, are given up", used>>20, st.cur.Load().link.ID())
		st.conn.Close()
	}
}

// longestGone is the stream connection whose client was heard from the longest ago, of
// those that answer nothing; nil while one is ending, whose memory is still in the count.
func (s *Server) longestGone() (longest *serverStreams) {
	var heard time.Time
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	for _, st := range s.streamConns {
		select {
		case <-st.conn.Done():
			return nil
		default:
		}
		ss := st.cur.Load()
		if at := ss.heardAt(); (longest == nil || at.Before(heard)) && ss.gone() {
			longest, heard = st, at
		}
	}
	return longest
}
