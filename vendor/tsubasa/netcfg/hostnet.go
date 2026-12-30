// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// GlobalIPv6 is the IPv6 global unicast space: everything a host reaches beyond
// its own links. Routing it into the TUN is what keeps IPv6 from leaving by the
// physical interface while a tunnel that only carries IPv4 is up.
const GlobalIPv6 = "2000::/3"

// The commands below are built here, apart from running them, so their shape is
// under test on every platform.

// linuxIPv6SinkArgs is the `ip` invocation that routes GlobalIPv6 into tun (add)
// or takes the route out again.
func linuxIPv6SinkArgs(tun string, add bool) []string {
	verb := "del"
	if add {
		verb = "add"
	}
	return []string{"-6", "route", verb, GlobalIPv6, "dev", tun, "metric", "1"}
}

// windowsIPv6SinkArgs is the same for netsh; the route lives in the active store
// only and goes when the adapter does.
func windowsIPv6SinkArgs(tunIndex int, add bool) []string {
	if add {
		return []string{"interface", "ipv6", "add", "route", "prefix=" + GlobalIPv6, "interface=" + strconv.Itoa(tunIndex), "store=active"}
	}
	return []string{"interface", "ipv6", "delete", "route", "prefix=" + GlobalIPv6, "interface=" + strconv.Itoa(tunIndex), "store=active"}
}

// linuxTunCommands are the `ip` invocations that give a TUN its addresses and
// MTU and bring it up. An IPv6 address goes on without duplicate address
// detection: nobody else is on a TUN, and the address would wait a second or
// two for it.
func linuxTunCommands(name string, v4, v6 netip.Prefix, mtu int) [][]string {
	var cmds [][]string
	if v4.IsValid() {
		cmds = append(cmds, []string{"addr", "replace", v4.String(), "dev", name}) // which a run before may have given it
	}
	if v6.IsValid() {
		cmds = append(cmds, []string{"-6", "addr", "replace", v6.String(), "dev", name, "nodad"})
	}
	return append(cmds,
		[]string{"link", "set", "dev", name, "mtu", strconv.Itoa(mtu)},
		[]string{"link", "set", "dev", name, "up"})
}

// windowsTun6Commands are the netsh invocations that give an adapter an IPv6
// address beside its IPv4 one: in the active store, as the adapter's other
// settings are, and without duplicate address detection, for which the
// address would wait.
func windowsTun6Commands(name string, v6 netip.Prefix, mtu int) [][]string {
	return [][]string{
		{"interface", "ipv6", "set", "interface", "interface=" + name, "dadtransmits=0", "store=active"},
		{"interface", "ipv6", "add", "address", "interface=" + name, "address=" + v6.String(), "store=active"},
		{"interface", "ipv6", "set", "subinterface", name, "mtu=" + strconv.Itoa(mtu), "store=active"},
	}
}

// bsdTun6Args is the ifconfig invocation that does the same on FreeBSD and
// macOS.
func bsdTun6Args(name string, v6 netip.Prefix) []string {
	return []string{name, "inet6", v6.Addr().String(), "prefixlen", strconv.Itoa(v6.Bits())}
}

// A TunDevice is the tunnel's adapter, as a gateway needs it: by its name, and to put a
// packet in as the tunnel does.
type TunDevice interface {
	Name() string
	Write([]byte) (int, error)
}

// gatewayMasquerade is a gateway's rules for iptables or ip6tables: the tunnel's network
// masqueraded out of wan, and what it sends by a port of shut by one from first to last.
func gatewayMasquerade(subnet, wan string, shut []uint16, first, last int) (rules [][]string) {
	rule := func(what ...string) {
		rules = append(rules, append(append([]string{"-w", "-t", "nat", "-A", "POSTROUTING", "-s", subnet, "-o", wan}, what...), "-m", "comment", "--comment", gatewayIptTag))
	}
	for _, run := range portRuns(shut, ":") {
		for _, proto := range []string{"udp", "tcp"} {
			rule("-p", proto, "--sport", run, "-j", "MASQUERADE", "--to-ports", fmt.Sprintf("%d-%d", first, last))
		}
	}
	rule("-j", "MASQUERADE")
	return rules
}

// otherGateways6 is otherGateways for IPv6: `ip6tables -t nat -S`, and nft's
// tables of the ip6 family.
func otherGateways6(ip6tNat, nftTables string) bool {
	if strings.Contains(ip6tNat, gatewayIptTag) {
		return true
	}
	for _, line := range strings.Split(nftTables, "\n") {
		if f := strings.Fields(line); len(f) >= 3 && f[0] == "table" && f[1] == "ip6" && strings.HasPrefix(f[2], gatewayNftPrefix) {
			return true
		}
	}
	return false
}

// gatewayNftTable is the nft table one gateway's NAT rule lives in: a table of
// its own, so that taking it out again is one command and touches nothing
// else, and named for the subnet, so that a second gateway on the host (with
// another tunnel subnet) has a table of its own too. Under one name for all,
// a gateway that started removed the table of the one already running.
func gatewayNftTable(tunSubnet string) string {
	return gatewayNftPrefix + "_" + strings.NewReplacer(".", "_", "/", "_", ":", "_").Replace(tunSubnet)
}

// gatewayNftPrefix begins every such table's name, and is the whole name of
// the table of a build before the tables were named for their subnets.
const gatewayNftPrefix = "tsubasa_gw"

// gatewayIptTag marks a gateway's iptables rules.
const gatewayIptTag = "tsubasa-gw"

// otherGateways reports whether the host still has the rules of a gateway of
// tsubasa's or yamabiko's -- another process's, once this one has taken its
// own out -- in iptables' NAT rules (`iptables -t nat -S`) or among nft's
// tables (`nft list tables`). IP forwarding, which every gateway needs and
// the first one turned on, is not turned off under the ones still running.
func otherGateways(iptNat, nftTables string) bool {
	if strings.Contains(iptNat, gatewayIptTag) || strings.Contains(iptNat, lanTag) {
		return true
	}
	for _, line := range strings.Split(nftTables, "\n") {
		if f := strings.Fields(line); len(f) >= 3 && f[0] == "table" && strings.HasPrefix(f[2], gatewayNftPrefix) {
			return true
		}
	}
	return false
}

// gatewayNftRules is the table that does the same, for a host without the iptables command (a
// current Debian installs only nft).
func gatewayNftRules(fam, subnet, wan string, shut []uint16, first, last int) string {
	others := ""
	if len(shut) > 0 {
		for _, proto := range []string{"udp", "tcp"} {
			others += fmt.Sprintf("\t\tFAM saddr SUBNET oifname \"WAN\" %s sport { %s } masquerade to :%d-%d\n", proto, strings.Join(portRuns(shut, "-"), ", "), first, last)
		}
	}
	return strings.NewReplacer("FAM", fam, "TABLE", gatewayNftTable(subnet), "SUBNET", subnet, "WAN", wan).Replace(`table FAM TABLE
delete table FAM TABLE
table FAM TABLE {
	chain postrouting {
		type nat hook postrouting priority 100;
` + others + `		FAM saddr SUBNET oifname "WAN" masquerade
	}
}
`)
}

// validateDNSServers checks the resolvers to hand to the TUN: IPv4 only, since
// the tunnel carries IPv4.
func validateDNSServers(servers []netip.Addr) error {
	for _, s := range servers {
		if !s.Is4() || s.IsUnspecified() || s.IsMulticast() {
			return fmt.Errorf("netcfg: DNS server %v is not a usable IPv4 address", s)
		}
	}
	return nil
}

// linkNames is what the system's resolver is to know of the adapter: the servers there
// that are to be asked for every name, and those that are asked for our own names alone.
type linkNames struct {
	every  []netip.Addr
	suffix string // of our own: a name without a dot is looked for under it too
	at     netip.Addr
}

// linuxDNSCommands are the resolvectl invocations that tell systemd-resolved so of tun. The
// domain "~." is every name, and the default-route flag has those that nobody's domain
// is in sent there.
func linuxDNSCommands(tun string, n linkNames) [][]string {
	dns, domain, every := []string{"dns", tun}, []string{"domain", tun}, "true"
	switch {
	case len(n.every) > 0:
		domain = append(domain, "~.")
	case n.suffix != "":
		n.every, every = []netip.Addr{n.at}, "false"
	default:
		return [][]string{{"revert", tun}}
	}
	for _, s := range n.every {
		dns = append(dns, s.String())
	}
	if n.suffix != "" {
		domain = append(domain, n.suffix)
	}
	return [][]string{dns, domain, {"default-route", tun, every}}
}

// windowsDNSCommands are the netsh invocations that give the TUN adapter servers
// as its resolvers, and the lowest interface metric so Windows asks them first.
func windowsDNSCommands(tun string, servers []netip.Addr) [][]string {
	var out [][]string
	for i, s := range servers {
		if i == 0 {
			out = append(out, []string{"interface", "ipv4", "set", "dnsservers", "name=" + tun, "source=static", "address=" + s.String(), "register=none", "validate=no"})
		} else {
			out = append(out, []string{"interface", "ipv4", "add", "dnsservers", "name=" + tun, "address=" + s.String(), "index=" + strconv.Itoa(i+1), "validate=no"})
		}
	}
	return append(out, []string{"interface", "ipv4", "set", "interface", "interface=" + tun, "metric=1"})
}

// windowsLetInArgs is the netsh invocation that adds a firewall rule for what comes
// from the addresses from to own, or, with none, takes it out.
func windowsLetInArgs(own netip.Addr, from []netip.Prefix) []string {
	const name = "name=yamabiko network"
	if len(from) == 0 {
		return []string{"advfirewall", "firewall", "delete", "rule", name}
	}
	list := make([]string, len(from))
	for i, p := range from {
		list[i] = p.String()
	}
	return []string{"advfirewall", "firewall", "add", "rule", name, "dir=in", "action=allow", "localip=" + own.String(), "remoteip=" + strings.Join(list, ",")}
}

// lanTag marks the rules a LAN gateway adds, so that they and nothing else
// are taken out again.
const lanTag = "yamabiko-lan"

// lanGatewayTable is the nft table that makes this machine a gateway into the
// tunnel for the devices of lans: what they send is masqueraded out of the
// tunnel or, for addresses outside it, the WAN interface; their DNS, to
// whatever server, goes to dns through the tunnel, where the names desk
// reads it, but for what they ask this machine, where it has a resolver that
// asks that way itself (asked); and TCP into the tunnel has its MSS clamped to
// the path. (That the host's firewall forwards it is openFor's.)
func lanGatewayTable(table string, lans []string, tun, wan string, dns netip.Addr, asked bool) string {
	here := ""
	if asked {
		here = "\t\tfib daddr type local return\n"
	}
	return strings.NewReplacer("TABLE", table, "HERE", here, "LANS", strings.Join(lans, ", "), "TUN", tun, "WAN", wan, "DNS", dns.String()).Replace(`table ip TABLE
delete table ip TABLE
table ip TABLE {
	chain asks {
		type nat hook prerouting priority -105; policy accept;
HERE		ip saddr { LANS } meta l4proto { tcp, udp } th dport 53 dnat to DNS
	}
	chain goes {
		type nat hook postrouting priority 100; policy accept;
		ip saddr { LANS } oifname { "TUN", "WAN" } masquerade
	}
	chain fits {
		type filter hook forward priority -150; policy accept;
		oifname "TUN" tcp flags & (syn | rst) == syn tcp option maxseg size set rt mtu
	}
}
`)
}

// lanGatewayRules are the iptables invocations (keepIptables) that do the same
// where there is no nft.
func lanGatewayRules(lans []string, tun, wan string, dns netip.Addr, asked bool) [][]string {
	c := []string{"-m", "comment", "--comment", lanTag}
	elsewhere := c
	if asked {
		elsewhere = append([]string{"-m", "addrtype", "!", "--dst-type", "LOCAL"}, c...)
	}
	var r [][]string
	for _, lan := range lans {
		r = append(r,
			append([]string{"-w", "-t", "nat", "-A", "POSTROUTING", "-s", lan, "-o", tun, "-j", "MASQUERADE"}, c...),
			append([]string{"-w", "-t", "nat", "-A", "POSTROUTING", "-s", lan, "-o", wan, "-j", "MASQUERADE"}, c...),
			append([]string{"-w", "-t", "nat", "-A", "PREROUTING", "-s", lan, "-p", "udp", "--dport", "53", "-j", "DNAT", "--to-destination", dns.String() + ":53"}, elsewhere...),
			append([]string{"-w", "-t", "nat", "-A", "PREROUTING", "-s", lan, "-p", "tcp", "--dport", "53", "-j", "DNAT", "--to-destination", dns.String() + ":53"}, elsewhere...),
		)
	}
	r = append(r, append([]string{"-w", "-t", "mangle", "-A", "FORWARD", "-o", tun, "-p", "tcp", "--tcp-flags", "SYN,RST", "SYN", "-j", "TCPMSS", "--clamp-mss-to-pmtu"}, c...))
	return r
}

// lanForwarded are the openings for the networks of a LAN gateway: what their devices
// send out by one of outs, the answers, and what openNAT lets in. Whether one of the networks reaches
// another, the guests' the rest of the house, is for the host's firewall to say.
func lanForwarded(lans []string, outs ...string) (list []opening) {
	for _, lan := range lans {
		for _, out := range outs {
			list = append(list, opening{hook: "forward", fam: "ip", ipt: []string{"-s", lan, "-o", out}, nft: "ip saddr " + lan + " oifname " + strconv.Quote(out), tag: lanTag})
		}
		list = append(list,
			opening{hook: "forward", fam: "ip", ipt: []string{"-d", lan, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED"},
				nft: "ip daddr " + lan + " ct state established,related", tag: lanTag},
			opening{hook: "forward", fam: "ip", ipt: []string{"-d", lan, "-m", "conntrack", "--ctstate", "DNAT"}, nft: "ip daddr " + lan + " ct status dnat", tag: lanTag})
	}
	return list
}

// ruleAs is an iptables invocation with its -A or -I made another: -D, or -C.
func ruleAs(verb string, r []string) []string {
	d := append([]string(nil), r...)
	for i := range d {
		if d[i] == "-A" || d[i] == "-I" {
			d[i] = verb
			break
		}
	}
	return d
}

// LANGatewayNets picks the networks a LAN gateway serves: those given, or
// else the private IPv4 networks this machine is on but for the tunnel's own.
// wan is the interface it goes out by.
func LANGatewayNets(given []netip.Prefix, tunSubnet netip.Prefix, wan string) []string {
	return lanNets(given, netsHere(), wan, tunSubnet)
}

func lanNets(given []netip.Prefix, here []netHere, wan string, tunSubnet netip.Prefix) (out []string) {
	src := given
	if len(src) == 0 {
		// A machine that stands between two networks serves the one that it does not go out by.
		between := slices.ContainsFunc(here, func(n netHere) bool { return n.wired && n.iface != wan && n.on.Addr().IsPrivate() })
		for _, n := range here {
			if n.on.Addr().IsPrivate() && !(between && n.iface == wan) { // a public network on a link is other people's
				src = append(src, n.on)
			}
		}
	}
	for i, p := range src {
		p = p.Masked()
		if !p.Addr().Is4() || (tunSubnet.IsValid() && p.Overlaps(tunSubnet)) ||
			slices.ContainsFunc(src[:i], func(q netip.Prefix) bool { return q.Masked() == p }) ||
			slices.ContainsFunc(src, func(q netip.Prefix) bool { return q.Bits() < p.Bits() && q.Contains(p.Addr()) }) { // nft has no set of both
			continue
		}
		out = append(out, p.String())
	}
	return out
}

// A netHere is a network that this machine is on, and by which interface; it is wired if that has a
// card, as one to containers or to virtual machines alone has not.
type netHere struct {
	on    netip.Prefix
	iface string
	wired bool
}

func netsHere() (all []netHere) {
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && i.Flags&net.FlagLoopback == 0 {
				all = append(all, netHere{p, i.Name, wired(i.Name)})
			}
		}
	}
	return all
}

// wired is whether Linux has a card for an interface: its own, or one of those it is made of, as a bridge is.
func wired(name string) bool {
	at := "/sys/class/net/" + name
	if _, err := os.Stat(at + "/device"); err == nil {
		return true
	}
	under, _ := filepath.Glob(at + "/lower_*")
	return slices.ContainsFunc(under, func(l string) bool { return wired(strings.TrimPrefix(filepath.Base(l), "lower_")) })
}
