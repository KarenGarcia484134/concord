// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"fmt"
	"net/netip"
	"strings"
)

// Linux takes a packet for any address of its own by any interface. So somebody on this machine's
// network could speak to its address in the tunnel, and tell by what came of that which
// connections it has there, and put something into one (CVE-2019-14899). shelterRules is the nft table that
// turns away what is for the addresses own and neither came by the tunnel's interface tun nor is this
// machine's; shelterRule the same for one of them by iptables, as wg-quick has it.
func shelterRules(name, tun string, own []netip.Addr) string {
	var rules strings.Builder
	for _, a := range own {
		fmt.Fprintf(&rules, "\t\t%s daddr %v iifname != %q fib saddr type != local drop\n", famOf(a), a, tun)
	}
	return strings.NewReplacer("TABLE", name, "RULES", rules.String()).Replace(`table inet TABLE
delete table inet TABLE
table inet TABLE {
	chain beside {
		type filter hook prerouting priority -300; policy accept;
RULES	}
}
`)
}

func shelterRule(tun string, own netip.Addr) []string {
	return []string{"-w", "-t", "raw", "-I", "PREROUTING", "-d", own.String(), "!", "-i", tun, "-m", "addrtype", "!", "--src-type", "LOCAL", "-j", "DROP", "-m", "comment", "--comment", "tsubasa-shelter"}
}

// nftName is an interface's name as it may stand in that of a table.
func nftName(iface string) string {
	return strings.NewReplacer("-", "_", ".", "_").Replace(journalName(iface))
}

func famOf(a netip.Addr) string {
	if a.Is6() {
		return "ip6"
	}
	return "ip"
}
