// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"time"
)

// Datagrams go on a stream as RFC 9221's do on a QUIC connection, and as
// RFC 9298 carries UDP: the stream is opened to "udp:host:port" -- its far end
// keeps a UDP socket to there -- and what goes between them is datagrams on
// it. A datagram goes in one packet, which the connection's rate control
// counts as any other: the datagrams and the streams share the path rather
// than fight over it. One that is lost is rebuilt from repairs, or asked for
// while it is of use (brief.go); to a peer that does not read stripes of
// datagrams it goes once, in a stripe with whatever else goes, and is
// rebuilt from that stripe's repairs or not at all. (All of that where the
// tunnel does not carry it as a packet of its own, which is better:
// Config.Datagrams.) Datagrams wait to go a
// short while only: past datagramMaxAge, or with the queue full, the oldest
// are dropped, which tells a sender with congestion control of its own (QUIC)
// to slow down, as a short queue in a router would.

// ErrDatagramTooLarge is SendDatagram's for a datagram no packet can hold.
var ErrDatagramTooLarge = errors.New("stream: datagram too large for a packet")

const (
	// Concord: UDPEx carries up to 4096 application bytes plus a destination envelope.
	MaxFragmentedDatagram = 4096
	addressEnvelope       = 256
	datagramSingle        = 0
	datagramFragment      = 1
	fragmentHeader        = 5
	fragmentExpiry        = 2 * time.Second
	maxAssemblies         = 64

	maxDatagramsOut  = 64                    // queued to go, all streams together
	maxDatagramsIn   = 4 << 20               // bytes arrived and unread, each stream: as much as a socket has room for
	maxDatagramsYet  = 128 << 10             // and before anybody has asked for one
	datagramMaxAge   = 50 * time.Millisecond // queued longer than this, a datagram is dropped
	datagramOverhead = 64                    // packet number, frame header and a short report beside it, at most
)

type outDatagram struct {
	s  *Stream
	b  []byte
	at time.Time
}

// MaxDatagram is the most a datagram may hold: as much whether or not the tunnel has a report
// to go behind a packet, for who sends them has found out how long they may be.
func (c *Conn) MaxDatagram() int { return c.cfg.MaxPacket() - datagramOverhead }

// MaxDatagram is Conn.MaxDatagram of the stream's.
func (s *Stream) MaxDatagram() int { return s.c.MaxDatagram() }

// SendDatagram queues p to go to the peer on the stream once, in one packet.
// It returns at once; a datagram that cannot go soon enough is dropped.
func (s *Stream) SendDatagram(p []byte) error { return s.SendDatagrams([][]byte{p}) }

// SendDatagrams is SendDatagram of several. Of those too long for a packet it says so, and
// sends the rest.
func (s *Stream) SendDatagrams(ps [][]byte) error {
	c := s.c
	wire := c.MaxDatagram()
	s.mu.Lock()
	err := s.err
	gone := s.resetSent || s.resetRecv || s.writeClosed
	limit := MaxFragmentedDatagram
	if s.addr == "udp:*" {
		limit += addressEnvelope
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if gone {
		return net.ErrClosed
	}
	if !c.cfg.UDPEx {
		if c.cfg.Datagrams != nil && c.cfg.Datagrams(s.id, ps) {
			c.mu.Lock()
			c.dgSent += uint64(len(ps))
			c.mu.Unlock()
			return nil
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return ErrClosed
		}
		for _, p := range ps {
			if len(p) > wire {
				err = ErrDatagramTooLarge
				continue
			}
			if len(c.dgOut) >= maxDatagramsOut {
				c.dgOut[0] = outDatagram{}
				c.dgOut = c.dgOut[1:]
				c.dgDropped++
			}
			c.dgOut = append(c.dgOut, outDatagram{s, append([]byte(nil), p...), time.Now()})
			c.dgWait.Store(true)
		}
		c.mu.Unlock()
		c.signal()
		return err
	}
	piece := wire - fragmentHeader
	var frames [][]byte
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	for _, p := range ps {
		if len(p) > limit || wire < 1 {
			err = ErrDatagramTooLarge
			continue
		}
		if len(p) <= wire-1 {
			frames = append(frames, append([]byte{datagramSingle}, p...))
			continue
		}
		if piece <= 0 {
			err = ErrDatagramTooLarge
			continue
		}
		count := (len(p) + piece - 1) / piece
		if count > maxDatagramsOut {
			err = ErrDatagramTooLarge
			continue
		}
		c.dgNext++
		id := c.dgNext
		for i, offset := 0, 0; offset < len(p); i, offset = i+1, offset+piece {
			chunk := p[offset:min(offset+piece, len(p))]
			frame := make([]byte, fragmentHeader+len(chunk))
			frame[0], frame[3], frame[4] = datagramFragment, byte(i), byte(count)
			binary.BigEndian.PutUint16(frame[1:3], id)
			copy(frame[fragmentHeader:], chunk)
			frames = append(frames, frame)
		}
	}
	c.mu.Unlock()
	if len(frames) == 0 {
		return err
	}
	if c.cfg.Datagrams != nil && c.cfg.Datagrams(s.id, frames) {
		c.mu.Lock()
		c.dgSent += uint64(len(frames))
		c.mu.Unlock()
		return err
	}
	now := time.Now()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if len(frames) > maxDatagramsOut {
		c.dgDropped += uint64(len(frames) - maxDatagramsOut)
		frames = frames[len(frames)-maxDatagramsOut:]
	}
	if shed := len(c.dgOut) + len(frames) - maxDatagramsOut; shed > 0 {
		clear(c.dgOut[:shed])
		c.dgOut = c.dgOut[shed:]
		c.dgDropped += uint64(shed)
	}
	for _, frame := range frames {
		c.dgOut = append(c.dgOut, outDatagram{s, frame, now})
	}
	c.dgWait.Store(true)
	c.mu.Unlock()
	c.signal()
	return err
}

func (s *Stream) UDPEx() bool { return s.c.cfg.UDPEx }

type datagramAssembly struct {
	until  time.Time
	chunks [][]byte
	size   int
	left   int
}

// Datagram takes a datagram of the stream so numbered, that came by itself (Config.Datagrams) or in
// a packet of the connection's. It may be there before the stream is opened. p is the connection's
// from here on.
func (c *Conn) Datagram(stream uint64, p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, _ := c.peerStreamLocked(stream); s != nil {
		if c.dgRecv++; s.receiveDatagram(p, time.Now()) {
			c.dgOverrun++
		}
	}
}

// Concord: reassemble only within the wire's bounded completion window.
func (s *Stream) receiveDatagram(p []byte, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resetRecv || s.resetSent || s.readClosed {
		return false
	}
	if s.c.cfg.UDPEx {
		p = s.decodeDatagram(p, now)
		if p == nil {
			return false
		}
	}
	return s.deliverDatagram(p)
}

func (s *Stream) decodeDatagram(p []byte, now time.Time) []byte {
	for id, assembly := range s.fragments {
		if !now.Before(assembly.until) {
			delete(s.fragments, id)
		}
	}
	limit := MaxFragmentedDatagram
	if s.addr == "" || s.addr == "udp:*" {
		limit += addressEnvelope
	}
	if len(p) == 0 {
		return nil
	}
	if p[0] == datagramSingle && len(p)-1 <= limit {
		return append(make([]byte, 0, len(p)-1), p[1:]...)
	}
	if p[0] != datagramFragment || len(p) <= fragmentHeader {
		return nil
	}
	id := binary.BigEndian.Uint16(p[1:3])
	index, total := int(p[3]), int(p[4])
	if total < 2 || total > maxDatagramsOut || index >= total {
		return nil
	}
	a := s.fragments[id]
	if a == nil {
		if len(s.fragments) == maxAssemblies {
			return nil
		}
		if s.fragments == nil {
			s.fragments = make(map[uint16]*datagramAssembly)
		}
		a = &datagramAssembly{until: now.Add(fragmentExpiry), chunks: make([][]byte, total), left: total}
		s.fragments[id] = a
	}
	if total != len(a.chunks) || a.chunks[index] != nil {
		return nil
	}
	chunk := p[fragmentHeader:]
	a.size += len(chunk)
	if a.size > limit {
		delete(s.fragments, id)
		return nil
	}
	a.chunks[index] = append([]byte(nil), chunk...)
	a.left--
	if a.left != 0 {
		return nil
	}
	delete(s.fragments, id)
	out := make([]byte, 0, a.size)
	for _, chunk := range a.chunks {
		out = append(out, chunk...)
	}
	return out
}

// ReadDatagram returns the next datagram the peer sent on the stream, waiting
// for one; io.EOF once the peer has closed the stream and none is left.
func (s *Stream) ReadDatagram() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dgRead = true
	if err := s.waitDatagram(); err != nil {
		return nil, err
	}
	return s.nextDatagram(), nil
}

// WaitDatagram returns once a ReadDatagram would not wait.
func (s *Stream) WaitDatagram() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.waitDatagram()
}

// waitDatagram waits until there is one, or an error in the place of any more (mu).
func (s *Stream) waitDatagram() error {
	if s.c.halted.Load() {
		return ErrHalted
	}
	for len(s.dgIn) == 0 {
		switch {
		case s.c.halted.Load():
			return ErrHalted
		case s.finRecv:
			return io.EOF
		case s.err != nil:
			return s.err
		case s.readClosed:
			return net.ErrClosed
		case !s.readDeadline.IsZero() && !time.Now().Before(s.readDeadline):
			return os.ErrDeadlineExceeded
		}
		s.cond.Wait()
	}
	return nil
}

// nextDatagram takes the oldest unread one. The caller holds s.mu.
func (s *Stream) nextDatagram() (p []byte) {
	p, s.dgIn[0] = s.dgIn[0], nil
	s.dgIn = s.dgIn[1:]
	s.dgHeld -= len(p)
	return p
}

// deliverDatagram keeps a datagram that arrived, dropping the oldest unread ones
// when the stream holds as many as it may. Caller holds s.mu.
func (s *Stream) deliverDatagram(p []byte) (overrun bool) {
	most := maxDatagramsYet
	if s.dgRead {
		most = maxDatagramsIn
	}
	s.dgIn = append(s.dgIn, p)
	for s.dgHeld += len(p); s.dgHeld > most; overrun = true {
		s.nextDatagram()
	}
	s.cond.Broadcast()
	return overrun
}

// datagramHead is the room the oldest queued datagram takes in a packet, 0
// with none queued. The caller does not hold c.mu.
func (c *Conn) datagramHead() int {
	if !c.dgWait.Load() {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.dgOut) == 0 {
		return 0
	}
	d := c.dgOut[0]
	return 1 + uvLen(d.s.id) + uvLen(uint64(len(d.b))) + len(d.b)
}

// uvLen is how many bytes putUv writes for v.
func uvLen(v uint64) int {
	n := 1
	for ; v >= 0x80; v >>= 7 {
		n++
	}
	return n
}

// fillDatagrams puts queued datagrams in the packet being built, oldest first,
// dropping those too old to be of use and any no packet can hold. The caller
// does not hold c.mu.
func (c *Conn) fillDatagrams(b []byte, maxPacket int, frames []sentFrame) ([]byte, []sentFrame) {
	if !c.dgWait.Load() {
		return b, frames // every packet built comes by here
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for len(c.dgOut) > 0 {
		d := c.dgOut[0]
		if now.Sub(d.at) > datagramMaxAge {
			c.crowded = now
			c.dgOut[0] = outDatagram{}
			c.dgOut = c.dgOut[1:]
			c.dgDropped++
			continue
		}
		nb := appendDatagram(b, d.s.id, d.b)
		if len(nb) > maxPacket {
			if c.headLen+len(nb)-len(b) > maxPacket+c.left {
				// A packet with nothing else in it, nor behind it, cannot hold it either.
				c.dgOut[0] = outDatagram{}
				c.dgOut = c.dgOut[1:]
				c.dgDropped++
				continue
			}
			break // the next packet
		}
		b = nb
		if now.Sub(d.at) > briefSpan {
			c.crowded = now
		}
		frames = append(frames, sentFrame{typ: fDatagram, id: d.s.id})
		c.dgOut[0] = outDatagram{}
		c.dgOut = c.dgOut[1:]
		c.dgSent++
		c.newData = true
	}
	c.dgWait.Store(len(c.dgOut) > 0)
	return b, frames
}
