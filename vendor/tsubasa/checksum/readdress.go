// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package checksum

import (
	"bytes"
	"encoding/binary"
	"net/netip"
)

// Readdress puts one address in the place of another in an IP packet, wherever it is an end's: the packet's own, or, in an
// ICMP error, that of the packet that it is about. The checksums follow (RFC 1624), and are as right as they were.
func Readdress(pkt []byte, from, to netip.Addr) {
	var room [2][16]byte
	was, is := inBytes(from, &room[0]), inBytes(to, &room[1])
	n := putEnds(pkt, was, is)
	at, proto := upper(pkt)
	if at == 0 {
		return
	}
	if len(pkt) > at+8 && quotes(proto, pkt[at]) {
		about := pkt[at+8:]
		had := ^Fold(Add(0, about))
		Readdress(about, from, to)
		has := ^Fold(Add(0, about))
		follow(pkt[at+2:], []byte{byte(had >> 8), byte(had)}, []byte{byte(has >> 8), byte(has)})
	}
	sum := 0
	switch proto {
	case 6:
		sum = at + 16
	case 17:
		sum = at + 6
	case 58:
		sum = at + 2
	}
	if sum == 0 || len(pkt) < sum+2 || proto == 17 && pkt[sum]|pkt[sum+1] == 0 {
		return // the ends are in none
	}
	for range n {
		follow(pkt[sum:], was, is)
	}
	if proto == 17 && pkt[sum]|pkt[sum+1] == 0 {
		pkt[sum], pkt[sum+1] = 0xff, 0xff
	}
}

func inBytes(a netip.Addr, room *[16]byte) []byte {
	if a.Is4() {
		four := a.As4()
		return room[:copy(room[:], four[:])]
	}
	*room = a.As16()
	return room[:]
}

// putEnds puts is in the place of was in the header of pkt, and says how often.
func putEnds(pkt, was, is []byte) (n int) {
	at, head, version := 12, 20, byte(4)
	if len(was) == 16 {
		at, head, version = 8, 40, 6
	}
	if len(is) != len(was) || len(pkt) < head || pkt[0]>>4 != version {
		return 0
	}
	for _, end := range [][]byte{pkt[at : at+len(was)], pkt[at+len(was) : at+2*len(was)]} {
		if bytes.Equal(end, was) {
			copy(end, is)
			if n++; version == 4 {
				follow(pkt[10:], was, is)
			}
		}
	}
	return n
}

// follow has the checksum that sum begins with be right for is in the place of was.
func follow(sum, was, is []byte) {
	s := uint32(^binary.BigEndian.Uint16(sum))
	for i := 0; i < len(was); i += 2 {
		s += uint32(^binary.BigEndian.Uint16(was[i:])) + uint32(binary.BigEndian.Uint16(is[i:]))
	}
	for s > 0xffff {
		s = s&0xffff + s>>16
	}
	binary.BigEndian.PutUint16(sum, ^uint16(s))
}

// quotes says whether an ICMP message of a type has in it what it is about.
func quotes(proto, kind byte) bool {
	return proto == 1 && (kind == 3 || kind == 11 || kind == 12) || proto == 58 && kind >= 1 && kind <= 4
}

// upper is where in an IP packet what it carries begins, and what that is; 0 for a piece that is not the first, and where that cannot be said.
func upper(pkt []byte) (at int, proto byte) {
	switch {
	case len(pkt) >= 20 && pkt[0]>>4 == 4:
		if at = int(pkt[0]&15) * 4; at < 20 || at >= len(pkt) || binary.BigEndian.Uint16(pkt[6:])&0x1fff != 0 {
			return 0, 0
		}
		return at, pkt[9]
	case len(pkt) >= 40 && pkt[0]>>4 == 6:
		at, proto = 40, pkt[6]
		for len(pkt) >= at+8 {
			switch proto {
			case 0, 43, 60: // options, a route
				proto, at = pkt[at], at+8+int(pkt[at+1])*8
			case 44:
				if binary.BigEndian.Uint16(pkt[at+2:])&^7 != 0 {
					return 0, 0
				}
				proto, at = pkt[at], at+8
			default:
				return at, proto
			}
		}
	}
	return 0, 0
}
