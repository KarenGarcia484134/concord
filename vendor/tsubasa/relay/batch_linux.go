// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

package relay

import (
	"cmp"
	"encoding/binary"
	"errors"
	"net"
	"slices"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// system is sendmmsg, and UDP generic segmentation offload for what is joined (Linux 4.18).
//
// The kernel takes what several loops write to one socket side by side. Go has them stand in line for it, and who has
// just written has it again before who waited is awake: with one processor for all, of three clients that downloaded one had
// next to nothing, and the loop that reads stood there with an answer to give for a third of a second. So a burst
// waits for nobody (Control), but where the socket has no room.
type system struct {
	c     syscall.RawConn
	four  bool // its addresses are IPv4's
	msgs  []unix.Mmsghdr
	iovs  []unix.Iovec
	names []unix.RawSockaddrInet6 // or IPv4's, in that room
	oob   []byte                  // segment-size control messages, one per message that needs one
	zone  string                  // the last that there was,
	scope uint32                  // and its number
}

// joinsUnasked: a server's runs have gone so since there are any.
const joinsUnasked = true

func systemOf(c *net.UDPConn) (s system, ok bool) {
	rc, err := c.SyscallConn()
	la, _ := c.LocalAddr().(*net.UDPAddr)
	return system{c: rc, four: la != nil && la.IP.To4() != nil}, err == nil
}

func (b *system) send(bufs [][]byte, addrs []*net.UDPAddr, joined bool) error {
	space, n := unix.CmsgSpace(2), len(bufs)
	b.msgs = slices.Grow(b.msgs[:0], n)
	b.iovs, b.names, b.oob = slices.Grow(b.iovs[:0], n)[:n], slices.Grow(b.names[:0], n)[:n], slices.Grow(b.oob[:0], n*space)[:n*space]
	defer func() { clear(b.msgs); clear(b.iovs) }()
	for i := 0; i < n; {
		j := i + 1
		if joined {
			j = eopOf(bufs, addrs, i)
		}
		for k, d := range bufs[i:j] {
			if len(d) > 0 {
				b.iovs[i+k].Base = &d[0]
			}
			b.iovs[i+k].SetLen(len(d))
		}
		var m unix.Mmsghdr
		m.Hdr.Iov = &b.iovs[i]
		m.Hdr.SetIovlen(j - i)
		if addrs != nil {
			if err := b.address(&m.Hdr, i, addrs[i]); err != nil {
				return err
			}
		}
		if j-i > 1 {
			oob := b.oob[i*space:][:space]
			putSegmentSize(oob, len(bufs[i]))
			m.Hdr.Control = &oob[0]
			m.Hdr.SetControllen(space)
		}
		b.msgs = append(b.msgs, m)
		i = j
	}
	var long error
	for ms := b.msgs; len(ms) > 0; {
		n, err := b.sendmmsg(ms)
		if !joined && errors.Is(err, errTooLong) { // for this machine's own link: those behind it may not be
			long, n = err, 1
		} else if err != nil {
			return err
		}
		ms = ms[n:]
	}
	return long
}

func (b *system) address(m *unix.Msghdr, i int, to *net.UDPAddr) error {
	n := &b.names[i]
	*n = unix.RawSockaddrInet6{Family: unix.AF_INET6}
	ip, room := to.IP.To16(), n.Addr[:]
	if m.Name, m.Namelen = (*byte)(unsafe.Pointer(n)), unix.SizeofSockaddrInet6; b.four {
		four := (*unix.RawSockaddrInet4)(unsafe.Pointer(n))
		four.Family = unix.AF_INET
		ip, room, m.Namelen = to.IP.To4(), four.Addr[:], unix.SizeofSockaddrInet4
	} else if to.Zone != "" {
		if to.Zone != b.zone {
			on, err := net.InterfaceByName(to.Zone)
			if err != nil {
				return err
			}
			b.zone, b.scope = to.Zone, uint32(on.Index)
		}
		n.Scope_id = b.scope
	}
	if copy(room, ip) != len(room) {
		return &net.AddrError{Err: "not an address of this socket's kind", Addr: to.IP.String()}
	}
	binary.BigEndian.PutUint16((*[2]byte)(unsafe.Pointer(&n.Port))[:], uint16(to.Port)) // it stands in the same place in both
	return nil
}

func (b *system) sendmmsg(ms []unix.Mmsghdr) (n int, err error) {
	try := func(fd uintptr) bool {
		r, _, no := unix.Syscall6(unix.SYS_SENDMMSG, fd, uintptr(unsafe.Pointer(&ms[0])), uintptr(len(ms)), 0, 0, 0)
		if n, err = int(r), nil; no != 0 {
			n, err = 0, no
		}
		return no != unix.EAGAIN && no != unix.EINTR
	}
	e := b.c.Control(func(fd uintptr) { try(fd) })
	if e == nil && (err == unix.EAGAIN || err == unix.EINTR) {
		e = b.c.Write(try)
	}
	return n, cmp.Or(e, err)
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
