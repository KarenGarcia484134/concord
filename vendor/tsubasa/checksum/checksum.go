// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package checksum is the Internet checksum (RFC 1071).
package checksum

import (
	"cmp"
	"encoding/binary"
	"math/bits"
)

// Of is the checksum of parts as one, each but the last of even length, and of beside, the numbers
// that a pseudo-header has besides the addresses, added up: the length and the protocol.
func Of(beside uint32, parts ...[]byte) uint16 {
	s := uint64(bits.ReverseBytes32(beside))
	for _, p := range parts {
		s = Add(s, p)
	}
	return Fold(s)
}

// UDP is Of for a UDP packet, in which 0 says that there is none.
func UDP(beside uint32, parts ...[]byte) uint16 { return cmp.Or(Of(beside, parts...), 0xffff) }

// Header puts its own into an IPv4 header.
func Header(ip []byte) {
	ip[10], ip[11] = 0, 0
	binary.BigEndian.PutUint16(ip[10:], Fold(Add(0, ip[:int(ip[0]&15)*4])))
}

// Add adds b to a sum that Fold makes a checksum of. It takes eight bytes at a time, little end
// first, which only turns the result's two bytes round. All but the last b of a sum are of even length.
func Add(s uint64, b []byte) uint64 {
	var c uint64
	for ; len(b) >= 64; b = b[64:] {
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b), 0)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[8:]), c)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[16:]), c)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[24:]), c)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[32:]), c)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[40:]), c)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[48:]), c)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(b[56:]), c)
		s += c
	}
	for len(b) > 0 {
		var last [8]byte
		n := copy(last[:], b)
		s, c = bits.Add64(s, binary.LittleEndian.Uint64(last[:]), 0)
		s += c
		b = b[n:]
	}
	return s
}

// Fold is the checksum that the sum s comes to.
func Fold(s uint64) uint16 {
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^bits.ReverseBytes16(uint16(s))
}
