// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"encoding/binary"
	"errors"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

const udpSendMsgSize = 2 // UDP_SEND_MSG_SIZE

// system is UDP send segmentation offload (Windows 10 2004): a burst is one message of up to 64 kB, and
// each beat of it, a datagram, as long as is said with it. Datagrams that are not joined go one at a time.
type system struct {
	c   *net.UDPConn
	msg []byte
	oob [unsafe.Sizeof(windows.WSACMSGHDR{}) + unsafe.Sizeof(uintptr(0))]byte
}

const joinsUnasked = false

func systemOf(c *net.UDPConn) (s system, ok bool) {
	if rc, err := c.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			_, err := windows.GetsockoptInt(windows.Handle(fd), windows.IPPROTO_UDP, udpSendMsgSize)
			ok = err == nil
		})
	}
	return system{c: c}, ok
}

func (s *system) send(bufs [][]byte, addrs []*net.UDPAddr, joined bool) error {
	var long error
	for i := 0; i < len(bufs); {
		j := i + 1
		if joined {
			j = eopOf(bufs, addrs, i)
		}
		msg, oob := bufs[i], []byte(nil)
		if j-i > 1 {
			s.msg = s.msg[:0]
			for _, b := range bufs[i:j] {
				s.msg = append(s.msg, b...)
			}
			h := (*windows.WSACMSGHDR)(unsafe.Pointer(&s.oob[0]))
			at := unsafe.Sizeof(*h)
			h.Len, h.Level, h.Type = at+4, windows.IPPROTO_UDP, udpSendMsgSize
			binary.NativeEndian.PutUint32(s.oob[at:], uint32(len(bufs[i])))
			msg, oob = s.msg, s.oob[:]
		}
		var to *net.UDPAddr
		if addrs != nil {
			to = addrs[i]
		}
		if _, _, err := s.c.WriteMsgUDP(msg, oob, to); err != nil {
			if joined || !errors.Is(err, errTooLong) {
				return err
			}
			long = err
		}
		i = j
	}
	return long
}

func gsoRefused(err error) bool {
	return errors.Is(err, windows.WSAEINVAL) || errors.Is(err, windows.WSAEMSGSIZE) || errors.Is(err, windows.WSAEOPNOTSUPP) || errors.Is(err, windows.WSAENOPROTOOPT)
}
