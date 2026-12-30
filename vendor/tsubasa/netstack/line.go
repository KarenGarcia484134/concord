// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netstack

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/sagernet/gvisor/pkg/tcpip"
	"github.com/sagernet/gvisor/pkg/tcpip/link/channel"
	"github.com/sagernet/gvisor/pkg/tcpip/stack"
)

// line is where a stack's packets go out, one after another. What finds no room waits for it, as backpressure has it: who takes them is on this machine,
// and one that was lost between here and there would be missed a fifth of a second later, and sent again.
type line struct {
	*channel.Endpoint
	waiting atomic.Int32

	mu    sync.Mutex
	room  *sync.Cond
	taken bool // somebody takes them (each): else what does not fit is lost
}

const lineRoom = 512

func newLine(mtu uint32) *line {
	l := &line{Endpoint: channel.New(lineRoom, mtu, "")}
	l.room = sync.NewCond(&l.mu)
	return l
}

func (l *line) WritePackets(pkts stack.PacketBufferList) (n int, err tcpip.Error) {
	if n, err = l.Endpoint.WritePackets(pkts); err != nil {
		return n, err
	}
	for all := pkts.AsSlice(); n < len(all) && l.waits(); {
		var rest stack.PacketBufferList
		for _, p := range all[n:] {
			rest.PushBack(p)
		}
		k, err := l.Endpoint.WritePackets(rest)
		if n += k; err != nil {
			return n, err
		}
	}
	return n, nil
}

// waits waits for room, and says whether there may be any.
func (l *line) waits() bool {
	l.waiting.Add(1)
	defer l.waiting.Add(-1)
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.taken && l.NumQueued() >= lineRoom {
		l.room.Wait()
	}
	return l.taken
}

// each gives use what goes out, until ctx is done. use may not have the stack send anything itself: that would
// wait for it.
func (l *line) each(ctx context.Context, use func(*stack.PacketBuffer)) {
	l.takes(true)
	defer l.takes(false)
	for {
		p := l.ReadContext(ctx)
		if p == nil {
			return
		}
		if l.waiting.Load() > 0 {
			l.mu.Lock()
			l.room.Signal()
			l.mu.Unlock()
		}
		use(p)
		p.DecRef()
	}
}

func (l *line) takes(is bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taken = is
	l.room.Broadcast()
}
