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
// it. A datagram goes in one packet, once. It is not sent again when lost: the
// application that sent it (a call, a game, QUIC with its own recovery) wants
// what is new, not what is late. But the packet it went in is one the
// connection's congestion controller and pacing count, as any other -- the
// datagrams and the streams share the path rather than fight over it -- and
// one a round of tail repairs covers, so that one lost at the end of a burst
// is rebuilt within the round trip. Datagrams wait to go a short while only:
// past datagramMaxAge, or with the queue full, the oldest are dropped, which
// tells a sender with congestion control of its own (QUIC) to slow down, as a
// short queue in a router would.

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
	maxDatagramsIn   = 64                    // arrived and unread, each stream
	datagramMaxAge   = 50 * time.Millisecond // queued longer than this, a datagram is dropped
	datagramOverhead = 64                    // packet number, frame header and a short report beside it, at most
)

type outDatagram struct {
	s  *Stream
	b  []byte
	at time.Time
}

// MaxDatagram is the most a datagram may hold now.
func (c *Conn) MaxDatagram() int { return c.cfg.MaxPacket() - datagramOverhead }

// SendDatagram queues p to go to the peer on the stream once, in one packet.
// It returns at once; a datagram that cannot go soon enough is dropped.
func (s *Stream) SendDatagram(p []byte) error {
	c := s.c
	wire := c.MaxDatagram()
	if !c.cfg.UDPEx && len(p) > wire {
		return ErrDatagramTooLarge
	}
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
	piece := wire - fragmentHeader
	count := 1
	if c.cfg.UDPEx {
		if len(p) > limit || wire < 1 {
			return ErrDatagramTooLarge
		}
		if len(p) > wire-1 {
			if piece <= 0 {
				return ErrDatagramTooLarge
			}
			count = (len(p) + piece - 1) / piece
			if count > maxDatagramsOut {
				return ErrDatagramTooLarge
			}
		}
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if shed := len(c.dgOut) + count - maxDatagramsOut; shed > 0 {
		clear(c.dgOut[:shed])
		c.dgOut = c.dgOut[shed:]
		c.dgDropped += uint64(shed)
	}
	now := time.Now()
	switch {
	case !c.cfg.UDPEx:
		c.dgOut = append(c.dgOut, outDatagram{s, append([]byte(nil), p...), now})
	case count == 1:
		c.dgOut = append(c.dgOut, outDatagram{s, append([]byte{datagramSingle}, p...), now})
	default:
		c.dgNext++
		for i, offset := 0, 0; offset < len(p); i, offset = i+1, offset+piece {
			chunk := p[offset:min(offset+piece, len(p))]
			frame := make([]byte, fragmentHeader+len(chunk))
			frame[0], frame[3], frame[4] = datagramFragment, byte(i), byte(count)
			binary.BigEndian.PutUint16(frame[1:3], c.dgNext)
			copy(frame[fragmentHeader:], chunk)
			c.dgOut = append(c.dgOut, outDatagram{s, frame, now})
		}
	}
	c.dgWait.Store(true)
	c.mu.Unlock()
	c.signal()
	return nil
}

func (s *Stream) UDPEx() bool { return s.c.cfg.UDPEx }

type datagramAssembly struct {
	until  time.Time
	chunks [][]byte
	size   int
	left   int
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
	} else {
		p = append([]byte(nil), p...)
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
	for {
		if len(s.dgIn) > 0 {
			p := s.dgIn[0]
			s.dgIn[0] = nil
			s.dgIn = s.dgIn[1:]
			return p, nil
		}
		if s.finRecv {
			return nil, io.EOF
		}
		if s.err != nil {
			return nil, s.err
		}
		if s.readClosed {
			return nil, net.ErrClosed
		}
		if !s.readDeadline.IsZero() && !time.Now().Before(s.readDeadline) {
			return nil, os.ErrDeadlineExceeded
		}
		s.cond.Wait()
	}
}

// pushDatagram keeps a datagram that arrived, dropping the oldest unread one
// when the stream holds maxDatagramsIn.
func (s *Stream) deliverDatagram(p []byte) (overrun bool) {
	if len(s.dgIn) >= maxDatagramsIn {
		s.dgIn[0] = nil
		s.dgIn = s.dgIn[1:]
		overrun = true
	}
	s.dgIn = append(s.dgIn, p)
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
			c.dgOut[0] = outDatagram{}
			c.dgOut = c.dgOut[1:]
			c.dgDropped++
			continue
		}
		nb := appendDatagram(b, d.s.id, d.b)
		if len(nb) > maxPacket {
			if c.headLen+len(nb)-len(b) > maxPacket {
				// A packet with nothing else in it cannot hold it either.
				c.dgOut[0] = outDatagram{}
				c.dgOut = c.dgOut[1:]
				c.dgDropped++
				continue
			}
			break // the next packet
		}
		b = nb
		frames = append(frames, sentFrame{typ: fDatagram, id: d.s.id})
		c.dgOut[0] = outDatagram{}
		c.dgOut = c.dgOut[1:]
		c.dgSent++
		c.newData = true
	}
	c.dgWait.Store(len(c.dgOut) > 0)
	return b, frames
}
