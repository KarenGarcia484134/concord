// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"fmt"
	"slices"
	"strings"
)

// What a client sends leaves a gateway by the port that the client took, unless a flow to the same
// place has that one. Whether a program of the host is there NAT does not ask. So a client could go
// out by the server's own port to where another client would come from, and what that one sent to
// the server went to the first (CVE-2021-3773); or by SSH's.
//
// A processor's branch predictor had the same hole, a table that all write to and all are led by,
// and was mended by writing down whose an entry is. lendRules does that for ports. Those of own are
// the host's from the start, and any other is from the first packet on that somebody sends to a program
// there, until nobody has begun with it for a day; a client that takes one of them goes out by one from first
// to last. Only the first packet of a flow sees any of this.
func lendRules(name string, nets []backNet, own []uint16, first, last int) string {
	var hosts []string
	for _, p := range own {
		hosts = append(hosts, fmt.Sprintf("udp . %d, tcp . %d", p, p))
	}
	elements := ""
	if len(hosts) > 0 {
		elements = " elements = { " + strings.Join(hosts, ", ") + " }"
	}
	var lends strings.Builder
	for i, n := range nets {
		if slices.ContainsFunc(nets[:i], func(m backNet) bool { return m.fam == n.fam && m.out == n.out }) {
			continue // with that one
		}
		var of []string
		for _, m := range nets[i:] {
			if m.fam == n.fam && m.out == n.out {
				of = append(of, m.subnet)
			}
		}
		fmt.Fprintf(&lends, "\t\toifname %q %s saddr { %s } meta l4proto { tcp, udp } masquerade to :%d-%d\n", n.out, n.fam, strings.Join(of, ", "), first, last)
	}
	return strings.NewReplacer("TABLE", name, "ELEMENTS", elements, "LENDS", lends.String()).Replace(`table inet TABLE
delete table inet TABLE
table inet TABLE {
	set own { type inet_proto . inet_service;ELEMENTS }
	set hosts { type inet_proto . inet_service; flags dynamic,timeout; timeout 1d; size 65535; }
	chain asked {
		type nat hook prerouting priority -94; policy accept;
		meta l4proto != { tcp, udp } return
		fib daddr type != local return
		socket transparent { 0, 1 } update @hosts { meta l4proto . th dport }
	}
	chain lends {
		type nat hook postrouting priority 99; policy accept;
		meta l4proto != { tcp, udp } return
		meta l4proto . th sport != @own meta l4proto . th sport != @hosts return
LENDS	}
}
`)
}

// lentPorts is where a client is given another port from: the widest run without one of own in
// first to last, which the system has for the flows of its own programs.
func lentPorts(first, last int, own []uint16) (from, to int) {
	taken := []int{last + 1}
	for _, p := range own {
		taken = append(taken, min(int(p), last+1))
	}
	slices.Sort(taken)
	from, to = first, first-1
	at := first
	for _, p := range taken {
		if p >= first {
			if p-at > to-from+1 {
				from, to = at, p-1
			}
			at = p + 1
		}
	}
	return from, to
}

// portRuns is ports as runs, first and last with sep between: 15300:15307.
func portRuns(ports []uint16, sep string) (runs []string) {
	list := slices.Compact(slices.Sorted(slices.Values(ports)))
	for i := 0; i < len(list); {
		j := i + 1
		for j < len(list) && list[j] == list[j-1]+1 {
			j++
		}
		run := fmt.Sprint(list[i])
		if j-i > 1 {
			run += sep + fmt.Sprint(list[j-1])
		}
		runs, i = append(runs, run), j
	}
	return runs
}
