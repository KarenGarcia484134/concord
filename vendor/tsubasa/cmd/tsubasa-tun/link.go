// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/AFK-in-RL/tsubasa/conf"
	"github.com/AFK-in-RL/tsubasa/netcfg"
	"github.com/AFK-in-RL/tsubasa/subscribe"
)

// served is what a server's settings say to its clients.
type served struct {
	listen, transport string
	look, lookSite    string // "": its clients obfuscate, which it knows them by
	tunAddr           string
	multi             bool
	password          string
	via               string    // theirs at another machine that they come by, which links is then given the address of
	peers             *conf.Doc // the -peers file; nil without one
}

// links are what the server's clients paste into yamabiko, one for each client
// of the -peers file, after its name, or the one that all have. at is where
// they reach it: a host, and a port where that is not the one it listens on.
func (s served) links(at string) ([]string, error) {
	host, port, err := net.SplitHostPort(at)
	if err != nil {
		host = strings.Trim(at, "[]")
		if _, port, err = net.SplitHostPort(s.listen); err != nil {
			return nil, err
		}
		if i := strings.IndexAny(port, "-,"); i > 0 {
			port = port[:i] // of several, the first: the server tells its clients the others
		}
	}
	v4, v6, err := netcfg.TunAddrs(s.tunAddr)
	if err != nil {
		return nil, err
	}
	node := subscribe.Node{Name: host, Server: net.JoinHostPort(host, port), Transport: s.transport, Password: s.password, Via: s.via}
	if s.transport == "auto" {
		node.Transport = "faketcp-auto"
	}
	if s.look != "" {
		node.Look, node.Hello = s.look, "browser"
		// A site of the server's own, given by its address, has no name to ask for: the client chooses one.
		if site, _, _ := net.SplitHostPort(s.lookSite); strings.Contains(site, ".") && net.ParseIP(site) == nil {
			node.SNI = site
		}
	} else {
		node.Obfs, node.ObfsPrefix = true, "tls"
	}
	link := func(n subscribe.Node) (string, error) {
		_, err := subscribe.ParseURI(n.URI())
		return n.URI(), err
	}
	if s.peers == nil {
		if s.password == "" {
			return nil, errors.New("there is no password to put in a link")
		}
		var ips []string
		for _, own := range []netip.Prefix{v4, v6} {
			if !own.IsValid() || !v4.IsValid() { // with IPv6 alone no yamabiko can do
				continue
			}
			// The one client's address; of several, their network, in which each
			// yamabiko picks itself one.
			ip := netip.PrefixFrom(own.Addr().Next(), own.Bits())
			if s.multi {
				ip = own.Masked()
			}
			ips = append(ips, ip.String())
		}
		node.IP = strings.Join(ips, ",")
		l, err := link(node)
		return []string{l}, err
	}
	peers, err := peersFromDoc(s.peers, func(string) []byte { return nil })
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range peers {
		if p.To != "" {
			out = append(out, fmt.Sprintf("%s  goes on to %s: the link is made there, with -link %s and, for -via-password, the password here", p.Name, p.To, node.Server))
			continue
		}
		n := node
		n.Password = s.peers.Str(p.Name+".password", "")
		var ips [2]string // IPv4, IPv6
		for _, allowed := range p.AllowedIPs {
			own, i := v4, 0
			if allowed.Addr().Is6() {
				own, i = v6, 1
			}
			if a := allowed.Addr(); own.IsValid() && ips[i] == "" {
				if !allowed.IsSingleIP() {
					a = a.Next() // of a network, its first address
				}
				ips[i] = netip.PrefixFrom(a, own.Bits()).String()
			}
		}
		n.IP = strings.Join(slices.DeleteFunc(ips[:], func(ip string) bool { return ip == "" }), ",")
		l, err := link(n)
		if err != nil {
			return nil, fmt.Errorf("[%s]: %w", p.Name, err)
		}
		out = append(out, p.Name+"  "+l)
	}
	return out, nil
}
