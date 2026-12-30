// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package ferry

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// forceRoom is SetReadBuffer past the system's limit (net.core.rmem_max), which root may.
func forceRoom(c syscall.Conn, n int) (ok bool) {
	if rc, err := c.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			ok = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, n) == nil
		})
	}
	return ok
}

func hold(t *net.TCPConn, n int) {
	const systems = 208 << 10 // net.core.rmem_max, unless somebody has set it
	if rc, err := t.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			if unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, n) != nil &&
				(n > systems || unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, n) != nil) {
				return
			}
			// The window is as wide as the buffer was until then, and stays so unless it is said: 64 kB on a new
			// connection, which is 6 Mbit/s over 100 ms.
			_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_WINDOW_CLAMP, n)
		})
	}
}

func holds(t *net.TCPConn) (n int64) {
	if rc, err := t.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			if v, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF); err == nil {
				n = int64(v)
			}
		})
	}
	return n
}
