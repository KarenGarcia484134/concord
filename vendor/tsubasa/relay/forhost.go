// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"encoding/binary"
	"net/netip"
	"slices"
)

// At a few addresses a cloud tells a machine who it is and gives it the passwords of what it may do there. It
// goes by who asks, and that is the server's host, whichever client has it ask. So no client reaches them, by a stream
// or by a packet. (What is on the link alone no stream goes to at all, but a tunnel's own addresses may be of that.)

var hostsOwn6 = []netip.Addr{
	netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("fd00:ec2::23"), // Amazon's
	netip.MustParseAddr("fd20:ce::254"),      // Google's
	netip.MustParseAddr("fd00:a9fe:a9fe::1"), // Akamai's
}

func hostsOwn4(a uint32) bool {
	switch a {
	case 169<<24 | 254<<16 | 169<<8 | 254, // nearly everybody's
		169<<24 | 254<<16 | 170<<8 | 2, 169<<24 | 254<<16 | 170<<8 | 23, // Amazon's for containers
		169<<24 | 254<<16 | 0<<8 | 23,    // Tencent's
		100<<24 | 100<<16 | 100<<8 | 200, // Alibaba's
		168<<24 | 63<<16 | 129<<8 | 16,   // Azure's
		192<<24 | 0<<16 | 0<<8 | 192:     // Oracle's
		return true
	}
	return false
}

// hostsOwn says whether a is one of them.
func hostsOwn(a netip.Addr) bool {
	if a = a.Unmap(); a.Is4() {
		b := a.As4()
		return hostsOwn4(binary.BigEndian.Uint32(b[:]))
	}
	return slices.Contains(hostsOwn6, a)
}

// forHost says whether a packet is for one of them.
func forHost(pkt []byte) bool {
	switch {
	case len(pkt) >= 20 && pkt[0]>>4 == 4:
		return hostsOwn4(binary.BigEndian.Uint32(pkt[16:]))
	case len(pkt) >= 40 && pkt[0]>>4 == 6 && pkt[24] == 0xfd:
		return hostsOwn(netip.AddrFrom16([16]byte(pkt[24:40])))
	}
	return false
}
