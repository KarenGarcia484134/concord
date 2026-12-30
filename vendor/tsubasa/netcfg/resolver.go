// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"net/netip"
	"slices"
	"strings"
)

// A router has a resolver that its devices ask: it knows them by their names, and what its owner
// has set there. resolverRules is the nft table by which what it asks others itself goes to server by
// the adapter tun, where the names desk reads it; own is this machine's address there. The resolver is
// known by whom it runs as (users), and nothing else that this machine asks is touched. One on its
// own network it may go on asking, as it does for the names of a company, unless that is whom it asks for all
// (upstream). By IPv6, which would go past, it is told that nobody is there, and asks by IPv4.
//
// It is a question that asks to have the answer found (RD, the 88th bit from where UDP begins). A resolver that
// finds it itself, from the root on, asks without, and goes on as it did.
//
// A machine with none, as many a desktop is, has each program ask for itself, whom the network it is on says:
// everyone but root is led there then, wherever that one is.
func resolverRules(table, tun string, own, server netip.Addr, users []string, upstream []netip.Addr) string {
	near, tcp := "ip daddr { 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16 }", ""
	if len(upstream) > 0 {
		var all []string
		for _, a := range upstream {
			all = append(all, a.String())
		}
		up := "{ " + strings.Join(all, ", ") + " }"
		near += " ip daddr != " + up
		tcp = "\t\tip daddr " + up + " tcp dport 53 dnat ip to SERVER\n"
	}
	if slices.Contains(users, everyone) {
		near, tcp = "ip daddr 127.0.0.0/8", "\t\tmeta nfproto ipv4 tcp dport 53 dnat ip to SERVER\n"
	}
	return strings.NewReplacer("TABLE", table, "TUN", tun, "OWN", own.String(), "USERS", strings.Join(users, ", "), "NEAR", near, "TCP", strings.ReplaceAll(tcp, "SERVER", server.String()), "SERVER", server.String()).Replace(`table inet TABLE
delete table inet TABLE
table inet TABLE {
	chain asks {
		type nat hook output priority -105; policy accept;
		meta skuid != { USERS } return
		NEAR return
		meta nfproto ipv4 udp dport 53 @th,87,1 1 dnat ip to SERVER
TCP	}
	chain six {
		type filter hook output priority 0; policy accept;
		meta skuid != { USERS } accept
		meta nfproto ipv6 oifname != "lo" udp dport 53 @th,87,1 1 reject
		meta nfproto ipv6 oifname != "lo" tcp dport 53 reject
	}
	chain goes {
		type nat hook postrouting priority 100; policy accept;
		oifname "TUN" ip saddr != OWN ct status dnat masquerade
	}
}
`)
}

// everyone is all that use a machine, but for root.
const everyone = "1-4294967294"

// atPort53 is the sockets (their inodes) that this machine is asked by, from what /proc/net/udp and
// udp6 say.
func atPort53(tables ...string) (inodes []string) {
	for _, t := range tables {
		for line := range strings.Lines(t) {
			// number, local address, remote, state, queues, timer, retransmissions, user, timeout, inode
			if f := strings.Fields(line); len(f) > 9 && strings.HasSuffix(f[1], ":0035") && !slices.Contains(inodes, f[9]) {
				inodes = append(inodes, f[9])
			}
		}
	}
	return inodes
}
