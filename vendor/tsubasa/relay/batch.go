// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux || windows

package relay

import (
	"net"
)

// batchWriter sends several datagrams in one system call: the stream layer's
// turns produce runs of packets, and a system call per packet was most of what
// a stream cost the end that sends. Runs of full-size datagrams of one size to
// one address go as one burst that the system cuts into its beats (joined): one trip
// down the stack for several instead of one each. Short datagrams go alone.
//
// A run is one packet to a queueing discipline, and netem, which stands for a bad
// path in tests, loses it whole. On a real path what is lost is lost behind the
// card, datagram by datagram, wherever a run begins or ends.
type batchWriter struct {
	system
	noGSO bool // the socket refused to have messages cut up: none is from now on
	// refused is why, until the caller has logged it (takeRefusal).
	refused error
	long    int    // takeLong
	joins   *joins // whether what is joined arrives; nil: it does

	// A server on several ports (PortSet): a writer for each socket, and a
	// datagram goes by the one its flow came to.
	set *PortSet
	per []*batchWriter

	fake *faketcpServerConn // a wire under TCP headers, which has a way of its own for runs
}

const (
	gsoMaxSegments = 64    // what every kernel takes (UDP_MAX_SEGMENTS)
	gsoMaxBytes    = 65000 // a message's payload, under the 64 kB a datagram may be
	gsoMinSize     = 1000  // smaller datagrams go alone
)

// newBatchWriter returns a writer for a UDP socket or a fake-TCP wire, or nil for
// any other, which then sends one datagram at a time. j says whether what is joined
// arrives from this host.
func newBatchWriter(w packetWire, j *joins) *batchWriter {
	switch w := w.(type) {
	case *PortSet:
		b := &batchWriter{set: w}
		for _, c := range w.socks {
			b.per = append(b.per, newBatchWriter(c, j))
		}
		for _, c := range w.fakes {
			b.per = append(b.per, newBatchWriter(c, j))
		}
		return b
	case *faketcpServerConn:
		return &batchWriter{fake: w}
	}
	c, ok := w.(*net.UDPConn)
	if !ok {
		return nil
	}
	s, ok := systemOf(c)
	if !ok {
		return nil
	}
	return &batchWriter{system: s, joins: j}
}

// write sends bufs[i] to addrs[i], all of them unless the socket fails; what is
// under TCP headers as a stack would if joined says that the peers read that
// (crypto.Cap312). addrs nil: to where the socket is connected.
func (b *batchWriter) write(bufs [][]byte, addrs []*net.UDPAddr, joined bool) error {
	if b.set != nil && b.set.known.Load() == 0 { // every flow is answered from the first socket
		defer b.hear(b.per[0], 0)
		return b.per[0].write(bufs, addrs, joined)
	}
	if b.set != nil || b.fake != nil {
		for i := 0; i < len(bufs); {
			j := i + 1
			for j < len(bufs) && sameAddr(addrs[j], addrs[i]) {
				j++
			}
			if b.fake != nil {
				if err := b.fake.l.WriteRun(bufs[i:j], toAddrPort(addrs[i]), joined); err != nil {
					return err
				}
				i = j
				continue
			}
			w := b.per[b.set.sockFor(addrs[i])]
			if err := w.write(bufs[i:j], addrs[i:j], joined); err != nil {
				return err
			}
			b.hear(w, i)
			i = j
		}
		return nil
	}
	if b.noGSO || !b.joins.arrive() {
		return b.send(bufs, addrs, false)
	}
	err := b.send(bufs, addrs, true)
	if err != nil && gsoRefused(err) {
		// Sent again whole: what went before the failure arrives twice,
		// which a receiver drops, once.
		err2 := b.send(bufs, addrs, false)
		if err2 != nil {
			return err2
		}
		if b.long = longerThanWay(bufs, addrs); b.long == 0 {
			b.noGSO, b.refused = true, err // the plain messages went: it was the segmentation
		}
		return nil
	}
	return err
}

// eopOf is where the run ends whose sop is bufs[i]: datagrams of one size to one address, but
// for a shorter last.
func eopOf(bufs [][]byte, addrs []*net.UDPAddr, i int) int {
	j, size, total := i+1, len(bufs[i]), len(bufs[i])
	if size < gsoMinSize {
		return j
	}
	for ; j < len(bufs) && j-i < gsoMaxSegments; j++ {
		n := len(bufs[j])
		if n > size || n < gsoMinSize || total+n > gsoMaxBytes || addrs != nil && !sameAddr(addrs[j], addrs[i]) {
			break
		}
		if total += n; n < size {
			return j + 1
		}
	}
	return j
}

// longerThanWay counts up to the first datagram that is longer than what passes on the way to where it goes, for all that the
// system knows: it does not segment such ones, and cuts each in two. 0 is none.
func longerThanWay(bufs [][]byte, addrs []*net.UDPAddr) int {
	if addrs == nil {
		return 0 // a client asks when it connects (Config.within)
	}
	for i, b := range bufs {
		if i > 0 && len(b) <= len(bufs[i-1]) && sameAddr(addrs[i], addrs[i-1]) {
			continue
		}
		room := mtuTo(addrs[i]) - udpHeaders
		if overIPv6(placeAt(addrs[i])) {
			room -= ipv6More
		}
		if room > 0 && len(b) > room {
			return i + 1
		}
	}
	return 0
}

// hear takes over what the writer of one socket says of the datagrams that it was given, from the i-th on.
func (b *batchWriter) hear(w *batchWriter, i int) {
	if w.refused != nil {
		b.refused, w.refused = w.refused, nil
	}
	if n := w.takeLong(); n > 0 {
		b.long = i + n
	}
}

// takeLong returns, once, which of the datagrams written last was too long for its way, counted from 1; 0 is none.
func (b *batchWriter) takeLong() int {
	n := b.long
	b.long = 0
	return n
}

// takeRefusal returns, once, why segmentation was given up.
func (b *batchWriter) takeRefusal() error {
	err := b.refused
	b.refused = nil
	return err
}

func sameAddr(a, b *net.UDPAddr) bool {
	return a == b || (a.Port == b.Port && a.IP.Equal(b.IP) && a.Zone == b.Zone)
}
