// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"bufio"
	"encoding/binary"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Behind is the device that sent what comes into the adapter from src for dst. What a gateway's
// devices send has this machine's own address there (lanGatewayTable), and the kernel's scoreboard of
// connections has whose it was. It is src itself where that has no other.
func Behind(udp bool, src, dst netip.AddrPort) netip.Addr {
	if from, ok := trackedBy(udp, src, dst); ok {
		return from
	}
	f, err := os.Open("/proc/thread-self/net/nf_conntrack") // a router's kernel may have that and no other way to ask
	if err != nil {
		return src.Addr()
	}
	defer f.Close()
	if from, ok := trackedIn(bufio.NewScanner(f), udp, src, dst); ok {
		return from
	}
	return src.Addr()
}

const (
	ctNested             = 1 << 15
	ctOrig, ctReply      = 1, 2 // of a connection, its ends as the one who began it had them, and as the other does
	ctIP, ctProto        = 1, 2 // of those
	ctNumber, ctSrc, ctD = 1, 2, 3
)

func attribute(kind uint16, parts ...[]byte) []byte {
	b := make([]byte, 4)
	for _, p := range parts {
		b = append(b, p...)
	}
	binary.NativeEndian.PutUint16(b, uint16(len(b)))
	binary.NativeEndian.PutUint16(b[2:], kind)
	return append(b, make([]byte, -len(b)&3)...)
}

// attributeOf is what b has of kind.
func attributeOf(b []byte, kind uint16) []byte {
	for len(b) >= 4 {
		n := int(binary.NativeEndian.Uint16(b))
		if n < 4 || n > len(b) {
			break
		}
		if binary.NativeEndian.Uint16(b[2:])&^ctNested == kind {
			return b[4:n]
		}
		b = b[min(len(b), (n+3)&^3):]
	}
	return nil
}

// trackedBy asks the kernel for the connection whose answers go from dst to src.
func trackedBy(udp bool, src, dst netip.AddrPort) (from netip.Addr, ok bool) {
	proto, family, ip := byte(unix.IPPROTO_TCP), byte(unix.AF_INET), uint16(1) // the destination's kind is the next
	if udp {
		proto = unix.IPPROTO_UDP
	}
	if src.Addr().Is6() {
		family, ip = unix.AF_INET6, 3
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return from, false
	}
	defer unix.Close(fd)
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1})
	port := func(p uint16) []byte { return binary.BigEndian.AppendUint16(nil, p) }
	body := append([]byte{family, unix.NFNETLINK_V0, 0, 0}, attribute(ctReply|ctNested,
		attribute(ctIP|ctNested, attribute(ip, dst.Addr().AsSlice()), attribute(ip+1, src.Addr().AsSlice())),
		attribute(ctProto|ctNested, attribute(ctNumber, []byte{proto}), attribute(ctSrc, port(dst.Port())), attribute(ctD, port(src.Port()))))...)
	msg := make([]byte, unix.SizeofNlMsghdr, unix.SizeofNlMsghdr+len(body))
	binary.NativeEndian.PutUint32(msg, uint32(cap(msg)))
	binary.NativeEndian.PutUint16(msg[4:], unix.NFNL_SUBSYS_CTNETLINK<<8|1) // IPCTNL_MSG_CT_GET
	binary.NativeEndian.PutUint16(msg[6:], unix.NLM_F_REQUEST)
	if unix.Sendto(fd, append(msg, body...), 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}) != nil {
		return from, false
	}
	b := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, b, 0)
	if err != nil || n < unix.SizeofNlMsghdr+4 || binary.NativeEndian.Uint16(b[4:]) == unix.NLMSG_ERROR {
		return from, false
	}
	return netip.AddrFromSlice(attributeOf(attributeOf(attributeOf(b[unix.SizeofNlMsghdr+4:n], ctOrig), ctIP), ip))
}

// trackedIn finds it in the kernel's table as a text: a line has the ends as the one who began it had
// them, and then as the other does.
func trackedIn(table *bufio.Scanner, udp bool, src, dst netip.AddrPort) (from netip.Addr, ok bool) {
	proto := "tcp"
	if udp {
		proto = "udp"
	}
	want := map[string]string{"src": dst.Addr().String(), "dst": src.Addr().String(), "sport": strconv.Itoa(int(dst.Port())), "dport": strconv.Itoa(int(src.Port()))}
	for table.Scan() {
		f := strings.Fields(table.Text())
		if len(f) < 4 || f[2] != proto {
			continue
		}
		var first string
		seen, fits := 0, 0
		for _, word := range f[3:] {
			k, v, found := strings.Cut(word, "=")
			if !found || want[k] == "" {
				continue
			}
			if seen++; seen == 1 {
				first = v
			} else if seen > 4 {
				if a, err := netip.ParseAddr(v); v == want[k] || err == nil && a.String() == want[k] {
					fits++
				}
			}
		}
		if fits == 4 {
			from, err := netip.ParseAddr(first)
			return from, err == nil
		}
	}
	return from, false
}
