// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"context"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// hearRoutes has each told of every route that comes into the main table, and whether it is by a
// gateway; and lost of there having been more than could be heard.
func hearRoutes(each func(p netip.Prefix, byGateway bool), lost func()) (func(context.Context), error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: unix.RTMGRP_IPV4_ROUTE | unix.RTMGRP_IPV6_ROUTE}); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return hearSocket(fd, func(b []byte) bool {
		msgs, err := syscall.ParseNetlinkMessage(b)
		for i := range msgs {
			if p, byGateway, ok := routeOf(&msgs[i]); ok {
				each(p, byGateway)
			}
		}
		return err != nil
	}, lost), nil
}

func routeOf(m *syscall.NetlinkMessage) (p netip.Prefix, byGateway, ok bool) {
	if m.Header.Type != unix.RTM_NEWROUTE || len(m.Data) < unix.SizeofRtMsg {
		return p, false, false
	}
	r := (*unix.RtMsg)(unsafe.Pointer(&m.Data[0]))
	if r.Table != unix.RT_TABLE_MAIN || r.Type != unix.RTN_UNICAST || r.Family != unix.AF_INET && r.Family != unix.AF_INET6 {
		return p, false, false
	}
	attrs, err := syscall.ParseNetlinkRouteAttr(m)
	if err != nil {
		return p, false, false
	}
	to := netip.IPv4Unspecified() // a default route names no network
	if r.Family == unix.AF_INET6 {
		to = netip.IPv6Unspecified()
	}
	for _, a := range attrs {
		switch a.Attr.Type {
		case unix.RTA_DST:
			if to, ok = netip.AddrFromSlice(a.Value); !ok {
				return p, false, false
			}
		case unix.RTA_GATEWAY, unix.RTA_VIA, unix.RTA_MULTIPATH:
			byGateway = true
		}
	}
	p = netip.PrefixFrom(to, int(r.Dst_len))
	return p, byGateway, p.IsValid()
}
