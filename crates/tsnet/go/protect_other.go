//go:build !android

package main

import (
	"net"

	"github.com/metacubex/tailscale/net/netmon"
)

func installPlatform() {
	netmon.RegisterInterfaceGetter(interfaces)
}

func interfaces() ([]netmon.Interface, error) {
	links, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]netmon.Interface, len(links))
	for i := range links {
		addrs, err := links[i].Addrs()
		if err != nil {
			addrs = []net.Addr{}
		}
		out[i] = netmon.Interface{Interface: &links[i], AltAddrs: addrs}
	}
	return filterTUNInterfaces(out), nil
}
