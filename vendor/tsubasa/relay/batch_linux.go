// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

package relay

import (
	"encoding/binary"
	"errors"
	"net"
	"unsafe"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"golang.org/x/sys/unix"
)

// system is sendmmsg, and UDP generic segmentation offload for what is joined (Linux 4.18).
type system struct {
	v4   *ipv4.PacketConn
	v6   *ipv6.PacketConn
	msgs []ipv4.Message
	oob  []byte // segment-size control messages, one per message that needs one
}

// joinsUnasked: a server's runs have gone so since there are any.
const joinsUnasked = true

func systemOf(c *net.UDPConn) (system, bool) {
	la, _ := c.LocalAddr().(*net.UDPAddr)
	if la != nil && la.IP.To4() != nil {
		return system{v4: ipv4.NewPacketConn(c)}, true
	}
	return system{v6: ipv6.NewPacketConn(c)}, true
}

func (b *system) send(bufs [][]byte, addrs []*net.UDPAddr, joined bool) error {
	b.msgs = b.msgs[:0]
	b.oob = b.oob[:0]
	space := unix.CmsgSpace(2)
	for i := 0; i < len(bufs); {
		j := i + 1
		if joined {
			j = eopOf(bufs, addrs, i)
		}
		m := ipv4.Message{Buffers: bufs[i:j:j]}
		if addrs != nil {
			m.Addr = addrs[i]
		}
		if j-i > 1 {
			start := len(b.oob)
			b.oob = append(b.oob, make([]byte, space)...)
			putSegmentSize(b.oob[start:], len(bufs[i]))
			m.OOB = b.oob[start : start+space : start+space]
		}
		b.msgs = append(b.msgs, m)
		i = j
	}
	defer clear(b.msgs)
	var long error
	for ms := b.msgs; len(ms) > 0; {
		var n int
		var err error
		if b.v4 != nil {
			n, err = b.v4.WriteBatch(ms, 0)
		} else {
			n, err = b.v6.WriteBatch(ms, 0)
		}
		if !joined && errors.Is(err, errTooLong) { // for this machine's own link: those behind it may not be
			long, n = err, 1
		} else if err != nil {
			return err
		}
		ms = ms[n:]
	}
	return long
}

// putSegmentSize writes a UDP_SEGMENT control message for segments of size
// bytes into c, which holds CmsgSpace(2).
func putSegmentSize(c []byte, size int) {
	h := (*unix.Cmsghdr)(unsafe.Pointer(&c[0]))
	h.Level = unix.SOL_UDP
	h.Type = unix.UDP_SEGMENT
	h.SetLen(unix.CmsgLen(2))
	binary.NativeEndian.PutUint16(c[unix.CmsgLen(0):], uint16(size))
}

// gsoRefused says whether a send failed for want of segmentation: a kernel
// or device without it, or a route whose path MTU the segments exceed.
func gsoRefused(err error) bool {
	return errors.Is(err, unix.EIO) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EMSGSIZE)
}
