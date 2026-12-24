// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

// Concord: large UDP payloads and out-of-order fragments retain their boundaries.
func TestUDPExReassemblesLargeDatagrams(t *testing.T) {
	cl, sv, _, _ := pair(t, pathSpec{rate: 40e6 / 8, delay: time.Millisecond, queueLimit: 50 * time.Millisecond},
		func(cfg *Config) { cfg.UDPEx = true })
	s, ss := datagramFlow(t, cl, sv)
	for _, size := range []int{1450, 3500, MaxFragmentedDatagram} {
		p := randomBytes(size)
		if err := s.SendDatagram(p); err != nil {
			t.Fatal(err)
		}
		got, err := ss.ReadDatagram()
		if err != nil || !bytes.Equal(got, p) {
			t.Fatalf("%d-byte round trip: got %d, %v", size, len(got), err)
		}
	}
	if err := s.SendDatagram(make([]byte, MaxFragmentedDatagram+1)); !errors.Is(err, ErrDatagramTooLarge) {
		t.Fatalf("oversized datagram: %v", err)
	}
}

func TestUDPExFragmentOrderAndExpiry(t *testing.T) {
	c := &Conn{cfg: Config{UDPEx: true}}
	s := newStream(c, 1, "udp:x:1", false)
	now := time.Now()
	piece := func(id, part byte, data string, at time.Time) {
		p := append([]byte{datagramFragment, 0, id, part, 2}, data...)
		s.receiveDatagram(p, at)
	}
	piece(1, 1, "expired", now)
	piece(2, 1, "world", now.Add(fragmentExpiry))
	piece(2, 0, "hello ", now.Add(fragmentExpiry))
	piece(1, 0, "old ", now.Add(fragmentExpiry))
	if len(s.dgIn) != 1 || string(s.dgIn[0]) != "hello world" {
		t.Fatalf("completion order or expiry is wrong: %q", s.dgIn)
	}
	s.receiveDatagram(append([]byte{datagramSingle}, []byte("ok")...), now.Add(2*fragmentExpiry))
	if len(s.fragments) != 0 || len(s.dgIn) != 2 || string(s.dgIn[1]) != "ok" {
		t.Fatalf("single datagram did not sweep expired fragment: pending=%d got=%q", len(s.fragments), s.dgIn)
	}
}

// datagramFlow opens a stream for datagrams and returns both ends of it.
func datagramFlow(t *testing.T, cl, sv *Conn) (*Stream, *Stream) {
	t.Helper()
	s, err := cl.Open("udp:x:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SendDatagram([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	ss := accept(t, sv, 3*time.Second)
	if ss.Addr() != "udp:x:1" {
		t.Fatalf("accepted %q", ss.Addr())
	}
	_ = ss.SetReadDeadline(time.Now().Add(3 * time.Second))
	if p, err := ss.ReadDatagram(); err != nil || string(p) != "hello" {
		t.Fatalf("first datagram %q, %v", p, err)
	}
	return s, ss
}
