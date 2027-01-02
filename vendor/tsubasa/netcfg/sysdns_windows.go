// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package netcfg

import (
	"net/netip"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SystemResolvers: the DNS servers of the adapter with that index.
func SystemResolvers(ifIndex int, _ string) []netip.Addr {
	for _, n := range networks(nil) {
		if n.Index == ifIndex {
			return n.Resolvers
		}
	}
	return nil
}

// networks are those that this machine is in, but for the tunnels of this program, and whether by one of ways.
func networks(ways map[uint32]bool) (list []Network) {
	_ = adapters(0, func(aa *windows.IpAdapterAddresses) bool {
		if aa.OperStatus != windows.IfOperStatusUp || strings.HasPrefix(windows.UTF16PtrToString(aa.Description), tunnelIs) {
			return false
		}
		var servers []string
		for d := aa.FirstDnsServerAddress; d != nil; d = d.Next {
			if ip := d.Address.IP(); ip != nil {
				servers = append(servers, ip.String())
			}
		}
		list = append(list, Network{int(aa.IfIndex), usableResolvers(servers), strings.ToLower(strings.Trim(windows.UTF16PtrToString(aa.DnsSuffix), ".")), ways[aa.IfIndex]})
		return false
	})
	return list
}

// adapters has each see one after the other of those that there are, with their IPv4 resolvers, until it has found what it is after.
func adapters(without uint32, each func(*windows.IpAdapterAddresses) (found bool)) (err error) {
	size := uint32(16 << 10)
	for range 3 {
		buf := make([]byte, size)
		aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err = windows.GetAdaptersAddresses(windows.AF_INET, without|windows.GAA_FLAG_SKIP_UNICAST|windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST, 0, aa, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		for ; err == nil && aa != nil && !each(aa); aa = aa.Next {
		}
		break
	}
	return err
}
