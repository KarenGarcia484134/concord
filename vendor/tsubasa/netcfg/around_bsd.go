// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build darwin || freebsd

package netcfg

import (
	"context"
	"net/netip"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// hearRoutes has each told of every route that is given to the system, and whether it is by a
// gateway; and lost of there having been more than could be heard.
func hearRoutes(each func(p netip.Prefix, byGateway bool), lost func()) (func(context.Context), error) {
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return hearSocket(fd, func(b []byte) bool {
		if len(b) < 4 || b[3] != unix.RTM_ADD && b[3] != unix.RTM_CHANGE {
			return false
		}
		msgs, err := route.ParseRIB(route.RIBTypeRoute, b)
		for _, m := range msgs {
			rm, ok := m.(*route.RouteMessage)
			if !ok || len(rm.Addrs) <= unix.RTAX_GATEWAY || !given(rm.Flags) {
				continue
			}
			if r, ok := ribSpec(rm, func(int) string { return "any" }); ok {
				if p, err := netip.ParsePrefix(r.prefix); err == nil {
					each(p, r.gateway != "")
				}
			}
		}
		return err != nil
	}, lost), nil
}

// given is whether a route is one that somebody gave the system, and not one that it made for
// itself as something was sent there.
func given(flags int) bool { return flags&unix.RTF_STATIC != 0 && !ribSkip(flags) }
