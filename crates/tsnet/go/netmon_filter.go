package main

import (
	"net"
	"net/netip"
	"slices"

	"github.com/sagernet/tailscale/net/netmon"
)

var (
	tunIPv4 = netip.MustParsePrefix("198.18.0.0/15")
	tunIPv6 = netip.MustParsePrefix("fdfe:dcba:9876::/48")
)

// Drop the whole TUN link so netmon cannot advertise its addresses as peer endpoints.
func filterTUNInterfaces(links []netmon.Interface) []netmon.Interface {
	return slices.DeleteFunc(links, func(link netmon.Interface) bool {
		return slices.ContainsFunc(link.AltAddrs, isTUNAddress)
	})
}

func isTUNAddress(addr net.Addr) bool {
	var ip net.IP
	switch a := addr.(type) {
	case *net.IPNet:
		ip = a.IP
	case *net.IPAddr:
		ip = a.IP
	default:
		return false
	}
	a, ok := netip.AddrFromSlice(ip)
	return ok && (tunIPv4.Contains(a.Unmap()) || tunIPv6.Contains(a))
}
