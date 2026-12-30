// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package ferry

import "net"

// Room is how many bytes of datagrams may wait where this program stands between a program and
// the site it speaks with. A download over QUIC comes in bursts, for which the browser's own socket
// has room; what a system gives one that does not ask holds 90 packets, or 50, and gVisor's stack 160.
const Room = 4 << 20

// MakeRoom gives a UDP socket room for that, or for as near to it as the system lets it. Any other
// connection it leaves as it is.
func MakeRoom(c net.Conn) {
	u, ok := c.(*net.UDPConn)
	if !ok || forceRoom(u, Room) {
		return
	}
	for n := Room; n > 64<<10 && u.SetReadBuffer(n) != nil; n = n / 4 * 3 { // the BSDs refuse what is over their limit
	}
}

// Holds is how much the kernel lets itself hold now of what comes on a TCP connection, with what it counts beside, which is as much again.
func Holds(c net.Conn) int64 {
	if t, ok := c.(*net.TCPConn); ok {
		return holds(t)
	}
	return 0
}

// Hold has the kernel hold no more than n bytes of what comes on a TCP connection and is not read yet, and let the other end
// send so far ahead. A program that may not go past the system's limit leaves the connection as it was where n is more.
func Hold(c net.Conn, n int) {
	if t, ok := c.(*net.TCPConn); ok {
		hold(t, n)
	}
}
