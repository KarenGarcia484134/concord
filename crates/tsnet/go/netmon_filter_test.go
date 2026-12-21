package main

import (
	"net"
	"testing"

	"github.com/sagernet/tailscale/net/netmon"
)

func TestFilterTUNInterfaces(t *testing.T) {
	link := func(name string, addrs ...net.Addr) netmon.Interface {
		return netmon.Interface{Interface: &net.Interface{Name: name}, AltAddrs: addrs}
	}
	lan := &net.IPNet{IP: net.IPv4(192, 168, 1, 2).To4()}
	links := []netmon.Interface{
		link("wifi", lan, &net.IPAddr{IP: net.ParseIP("fdfe:dcba:9877::1")}),
		link("v4", &net.IPNet{IP: net.IPv4(198, 18, 0, 1).To4()}),
		link("mixed", lan, &net.IPNet{IP: net.ParseIP("::ffff:198.19.255.254")}),
		link("empty"),
		link("v6", &net.IPAddr{IP: net.ParseIP("fdfe:dcba:9876:abcd::2")}),
		link("tun0", &net.IPNet{IP: net.ParseIP("198.51.100.1")}),
	}
	got := filterTUNInterfaces(links)
	if len(got) != 3 || got[0].Name != "wifi" || got[1].Name != "empty" || got[2].Name != "tun0" {
		t.Fatalf("unexpected interfaces: %v", got)
	}
	if len(got[0].AltAddrs) != 2 || got[0].AltAddrs[0] != lan {
		t.Fatal("retained interface addresses changed")
	}
}
