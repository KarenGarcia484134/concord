// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/link"
	"github.com/AFK-in-RL/tsubasa/mesh"
)

// Another node's clients, who come to this one.
//
// A client that has a password at one node's server may come to it by another node, where it has one
// that says so (Peer.To). It has a session with that node, as with the first relay of a chain, which
// carries one of its own with the server (carry.go). The node hands the datagrams of that on, as it does
// those of two others (via.go). It cannot read them, and puts them in no order. Those that the session leaves
// to be repaired on its way are, on each of the two (frame.ViaKept).
//
// To the two nodes the client is an outsider: the session that it came on, and its channel there. The
// server knows it by an address that stands for both and for the node between, as a client like any
// other that comes from there.

// outsider is a client that came to a node: by the number that has for the session it came on, and its channel.
type outsider struct {
	of      uint32
	channel uint16
}

// node is what stands for it in the place of a node, in a VIA frame.
func (o outsider) node() (id mesh.ID) {
	binary.BigEndian.PutUint32(id[:], o.of)
	binary.BigEndian.PutUint16(id[4:], o.channel)
	return id
}

// at is the address that stands for it, which came to node r.
func (o outsider) at(r mesh.ID) netip.AddrPort {
	a := byWay(r).Addr().As16()
	binary.BigEndian.PutUint32(a[4:], o.of)
	return netip.AddrPortFrom(netip.AddrFrom16(a), o.channel)
}

// outsiderAt is who is at addr, which stands for a way; not is: the node that the session is with.
func outsiderAt(addr *net.UDPAddr) (o outsider, is bool) {
	o = outsider{binary.BigEndian.Uint32(addr.IP[4:]), uint16(addr.Port)}
	return o, o.of != 0
}

// pass has datagrams of an outsider's, or for one, go to node r: a burst of them, each a flit of its own in a frame
// where there is a way straight there that has the room. Else one goes as a datagram of the two nodes' own, by any
// way and in as many packets as it takes. With frame.ViaKept in how, what is lost on the way is to be found. It
// returns how many did not go, and why the last of those.
func (x *Mesh) pass(r mesh.ID, o outsider, how uint8, datagrams ...[]byte) (failed int, err error) {
	how |= frame.ViaOutsider
	s := (*x.direct.Load())[r]
	var path uint8
	var straight bool
	if s != nil {
		path, straight = s.link.DirectPath()
	}
	b := sealingFor(len(datagrams))
	defer b.done()
	run, now := b.ws[:0], time.Now()
	for i, d := range datagrams {
		on, wires, e := s, [][]byte(nil), errAway
		if straight && how&frame.ViaKept == 0 {
			var w []byte
			if w, e = s.link.AppendVia(b.beat(i), path, o.node(), how, d, now); e == nil {
				run = append(run, w)
				continue
			}
		} else if straight {
			wires, e = s.link.EncodeViaKept(o.node(), how, d)
		}
		if e != nil {
			if on, e = x.spokenOn(r), errAway; on != nil {
				var f []byte
				if f, e = frame.AppendVia(nil, o.node(), how, d, 0); e == nil {
					wires, e = on.link.Encode(f)
				}
			}
		}
		for _, w := range wires {
			on.send(w)
		}
		if e != nil {
			failed, err = failed+1, e
		}
	}
	if len(run) > 0 {
		s.run(run)
	}
	return failed, err
}

// toOutsider has a batch go that is sealed for ss's client, each behind wrapRoom bytes, if that is an outsider.
func (s *Server) toOutsider(ss *serverSession, ws [][]byte, addr *net.UDPAddr) bool {
	by, way := wayOf(addr)
	if !way {
		return false
	}
	o, is := outsiderAt(addr)
	if is {
		for i, w := range ws {
			ws[i] = w[wrapRoom:] // nothing wraps it
			ss.out.Add(uint64(len(ws[i])))
		}
		_, _ = s.cfg.Mesh.pass(by, o, frame.ViaToMaker, ws...)
	}
	return is
}

// spokenOn is the session that this node and another speak on, nil while there is none.
func (x *Mesh) spokenOn(id mesh.ID) *nodeSession {
	x.mu.Lock()
	defer x.mu.Unlock()
	if n := x.near[id]; n != nil {
		return n.spoken()
	}
	return nil
}

// viaPacket is a frame that came as a datagram (pass).
func viaPacket(pkt []byte) (ev link.Event, ok bool) {
	if len(pkt) == 0 || pkt[0] != byte(frame.TypeVia) {
		return ev, false
	}
	f, err := frame.Parse(pkt)
	return link.Event{Type: link.EventVia, Data: f.Data, Node: f.Node, How: uint8(f.How)}, err == nil
}

// cameOf takes a datagram that a node hands on: of an outsider's that came to it, or for one that
// came here.
func (x *Mesh) cameOf(from mesh.ID, ev link.Event) {
	o := outsider{binary.BigEndian.Uint32(ev.Node[:]), binary.BigEndian.Uint16(ev.Node[4:])}
	if ev.How&frame.ViaToMaker == 0 {
		if _, guest := (*x.guests.Load())[from]; !guest && o.of != 0 && o.channel != 0 {
			x.server.byWay(x.ctx, net.UDPAddrFromAddrPort(o.at(from)), mesh.ID{}, ev.Data)
		}
		return
	}
	x.wmu.Lock()
	w := x.onward[o.of]
	x.wmu.Unlock()
	if w != nil && *w.to.Load() == from {
		c := classed{ev.Data, uint32(o.channel), true}
		if ev.How&frame.ViaKept != 0 {
			c = classed{b: c.datagram()} // which this session repairs, too
		}
		offer(w.back, c, "for a client who came here")
	}
}

// onward is the upstream of a session whose client goes on to another node.
type onward struct {
	x        *Mesh
	name     string // the node's
	id       uint32 // the client's number (outsider.of)
	to       atomic.Pointer[mesh.ID]
	sought   int64        // when it was last looked for by its name, and not had
	up, back chan classed // the skid buffers, one each way
	ctx      context.Context
	close    context.CancelFunc
}

func (x *Mesh) onwardTo(name string) *onward {
	w := &onward{x: x, name: name, up: make(chan classed, carryQueue), back: make(chan classed, carryQueue)}
	w.ctx, w.close = context.WithCancel(x.ctx)
	w.to.Store(new(mesh.ID))
	x.wmu.Lock()
	defer x.wmu.Unlock()
	for w.id == 0 || x.onward[w.id] != nil {
		x.lastOnward++
		w.id = x.lastOnward
	}
	x.onward[w.id] = w
	go w.pumpUp()
	return w
}

var (
	errOldNode = errors.New("it runs a version that takes nobody by way of another machine")
	errAway    = errors.New("there is no session with it now")
)

func (w *onward) bareUp(channel uint32, pkt []byte) {
	if channel <= 0xffff {
		offer(w.up, carriedPacket(pkt, channel, true), "of a client who came here")
	}
}

func (w *onward) WriteApp(app []byte) error {
	if len(app) > carryHdr {
		offer(w.up, classed{bytes.Clone(app[carryHdr:]), uint32(binary.BigEndian.Uint16(app)), false}, "of a client who came here")
	}
	return nil
}

// pumpUp hands on what the client sends on its channels, and of what goes as it is a burst at once.
func (w *onward) pumpUp() {
	_ = w.seek()
	room := make([][]byte, 0, togetherMost)
	var c classed
	for has := false; ; {
		if !has {
			var err error
			if c, err = takeClassed(w.up, nil, w.ctx.Done()); err != nil {
				return
			}
		}
		first, run := c, append(room, c.b)
		for {
			if c, has = moreClassed(w.up); !has || !first.bare || !c.bare || c.channel != first.channel || len(run) == cap(run) {
				break
			}
			run = append(run, c.b)
		}
		how := uint8(0)
		if !first.bare {
			how = frame.ViaKept
		}
		w.on(outsider{w.id, uint16(first.channel)}, how, run)
	}
}

// on hands on what the client has sent on one of its channels.
func (w *onward) on(o outsider, how uint8, run [][]byte) {
	for again := false; o.channel != 0; again = true {
		to := *w.to.Load()
		failed, err := len(run), errOldNode
		if s := (*w.x.direct.Load())[to]; s == nil || s.link.PeerAnnounced(crypto.CapOutsiders) {
			failed, err = w.x.pass(to, o, how, run...)
		}
		if err == errAway && !again {
			if err = w.seek(); err == nil {
				continue
			}
		}
		for ; err != nil && failed > 0; failed-- {
			if n, due := w.x.flaws.count(time.Now()); due {
				w.x.cfg.notef("%d datagram(s) of clients who come here and go on to %s did not go: %v", n, w.name, err)
			}
		}
		return
	}
}

// seek finds the node of the name: it may be a machine that has yet to come, or another than it was.
func (w *onward) seek() error {
	now := time.Now().UnixNano()
	if now-w.sought < int64(time.Second) {
		return errAway
	}
	w.sought = now
	to, by, err := w.x.ByName(w.name)
	switch {
	case err != nil:
	case by != (mesh.ID{}):
		err = errors.New("they go to one machine, and not by way of a second")
	case to == w.x.State().Self:
		err = errors.New("that is this machine")
	default:
		w.to.Store(&to)
	}
	return err
}

func (w *onward) ReadApp() ([]byte, error) { return asDatagram(w.nextBack()) }

func (w *onward) nextBack() (classed, error) { return takeClassed(w.back, nil, w.ctx.Done()) }

func (w *onward) backs() chan classed { return w.back }

// Hops is how the way on is doing, for the client when it asks (Middle).
func (w *onward) Hops() []link.HopStatus {
	s := w.x.spokenOn(*w.to.Load())
	if s == nil {
		return nil
	}
	return []link.HopStatus{s.link.SegmentStatus()}
}

func (w *onward) Close() error {
	w.close()
	w.x.wmu.Lock()
	defer w.x.wmu.Unlock()
	delete(w.x.onward, w.id)
	return nil
}
