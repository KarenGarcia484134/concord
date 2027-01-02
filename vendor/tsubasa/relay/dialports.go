// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"net"
	"net/netip"
	"slices"
)

// A session made on one of a server's ports carries on over the others
// (explore.go), but a port can stop answering while the others go on: a
// censor that judged a flow blocks the client's traffic to that port for
// minutes, or closes the port for good. So the client keeps each server's
// ports and addresses and sends a handshake to the place last found answering:
// at first the one it was given; once the flows to the session's own have
// died, that of a flow that carries the traffic; once a handshake goes
// unanswered, the server's next.
type dialPlan struct {
	places []netip.AddrPort // the server's ports as it gave them, at each of its addresses
	spare  []netip.AddrPort // and those it has to spare (crypto.CapElsewhere)
	at     netip.AddrPort   // where the next handshake goes; the zero value: where the client was given
	turn   int              // which place is next beside one that is doubted
}

// portsOf is the ports that a server listens on, and those it has to spare, in what it said.
func portsOf(said []uint16) (own, spare []uint16) {
	if i := slices.Index(said, 0); i >= 0 {
		return said[:i], said[i+1:]
	}
	return said, nil
}

// dialAddr is where a handshake with server goes.
func (c *Client) dialAddr(server *net.UDPAddr) *net.UDPAddr {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.planOfLocked(server); p != nil && p.at.IsValid() && p.at != placeAt(server) {
		return net.UDPAddrFromAddrPort(p.at)
	}
	return server
}

// beside is another place of server's that is asked at the same time as at, in the name of
// another site, under a look: where a session is that answers nothing (doubting), the next of
// those there are each time; and as a client begins, the port it was given, where one that was
// told of later is what answered last. The zero value for none.
func (c *Client) beside(server *net.UDPAddr, at netip.AddrPort) netip.AddrPort {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.planOfLocked(server)
	if p == nil || !c.cfg().lookQUIC() || c.overTCP.Load() {
		return netip.AddrPort{}
	}
	if own := placeAt(server); c.link == nil && at != own && slices.Contains(p.places, own) {
		return own
	} else if c.doubting.Load() != server {
		return netip.AddrPort{}
	}
	others := slices.DeleteFunc(slices.Concat(p.places, p.spare), func(a netip.AddrPort) bool { return a == at })
	if len(others) == 0 {
		return netip.AddrPort{} // it is given one port alone
	}
	p.turn++
	return others[(p.turn-1)%len(others)]
}

// tcpAddr is where a flow under TCP headers goes: the further ways to server
// are UDP's. nil: there is nowhere, the server being a node that is reached by others
// alone.
func (c *Client) tcpAddr(server *net.UDPAddr) *net.UDPAddr {
	if c.cfg().further != nil {
		if c.cfg().straight != nil {
			if at := c.cfg().straight(); len(at) > 0 {
				return net.UDPAddrFromAddrPort(at[0])
			}
		}
		return nil
	}
	a := c.dialAddr(server)
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.dial[server.String()]; !a.IP.Equal(server.IP) || p != nil && slices.Contains(p.spare, placeAt(a)) || c.cfg().ports() != nil {
		return server
	}
	return a
}

// learnPorts takes the ports server said it has, and those it has to spare.
func (c *Client) learnPorts(server *net.UDPAddr, ports []uint16, spare ...uint16) {
	if c.cfg().further != nil {
		return // a node is asked everywhere (asknode.go)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keepLocked(server, c.planLocked(server, ports, spare...))
}

func (c *Client) planLocked(server *net.UDPAddr, ports []uint16, spare ...uint16) *dialPlan {
	places, own := c.cfg().places(server, ports), c.cfg().ports()
	if own != nil {
		spare = nil
	} else if len(places) == 0 || len(places)+len(spare) < 2 {
		delete(c.dial, server.String())
		return nil
	}
	if c.dial == nil {
		c.dial = make(map[string]*dialPlan)
	}
	p := c.dial[server.String()]
	if p == nil {
		p = &dialPlan{}
		c.dial[server.String()] = p
	}
	p.places, p.spare = places, nil
	for _, port := range spare {
		p.spare = append(p.spare, netip.AddrPortFrom(placeAt(server).Addr(), port))
	}
	if own != nil && !slices.Contains(places, p.at) {
		p.at = places[0]
	}
	return p
}

// goesTo is where the server is asked for a session, and where the flows of a path go in turn: one place, or each of the ports that the
// client is to go to, that one first.
func (c Config) goesTo(at *net.UDPAddr) []*net.UDPAddr {
	ats := []*net.UDPAddr{at}
	if c.Transport == "faketcp" {
		return ats
	}
	for _, port := range c.ports() {
		if a := netip.AddrPortFrom(c.server.Addr(), port); a != placeAt(at) {
			ats = append(ats, net.UDPAddrFromAddrPort(a))
		}
	}
	return ats
}

// keepLocked has the next run know a server's ports, the one that answered last first: one that
// is cut off now may be for minutes, and the server is not asked for others until it is reached.
func (c *Client) keepLocked(server *net.UDPAddr, p *dialPlan) {
	if p == nil || !c.cfg().lookQUIC() {
		return
	}
	ports := []uint16{uint16(server.Port)}
	if p.at.IsValid() && p.at.Addr() == placeAt(server).Addr() {
		ports[0] = p.at.Port()
	}
	for _, a := range slices.Concat(p.places, p.spare) {
		if a.Addr() == placeAt(server).Addr() && !slices.Contains(ports, a.Port()) {
			ports = append(ports, a.Port())
		}
	}
	c.cfg().Sites.keep(placeAt(server), ports)
}

// planOfLocked is what the client knows of server's places, nil if there is one alone. A
// server not heard from yet has the port the client was given, at each of its addresses.
func (c *Client) planOfLocked(server *net.UDPAddr) *dialPlan {
	if c.cfg().ports() != nil {
		return c.planLocked(server, nil)
	}
	if p := c.dial[server.String()]; p != nil {
		return p
	}
	if c.cfg().lookQUIC() {
		if kept := c.cfg().Sites.ports(placeAt(server)); len(kept) > 1 {
			own := uint16(server.Port)
			p := c.planLocked(server, []uint16{own}, slices.DeleteFunc(slices.Clone(kept), func(port uint16) bool { return port == own })...)
			p.at = netip.AddrPortFrom(placeAt(server).Addr(), kept[0])
			return p
		}
	}
	if len(c.cfg().Also) == 0 {
		return nil
	}
	return c.planLocked(server, []uint16{uint16(server.Port)})
}

// dialFailed moves the next handshake with server on from tried, which did not
// answer, to the server's next place; it says which, the zero value for none.
func (c *Client) dialFailed(server, tried *net.UDPAddr) netip.AddrPort {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.planOfLocked(server)
	if p == nil {
		return netip.AddrPort{}
	}
	i := slices.Index(p.places, placeAt(tried))
	if p.at = p.places[(i+1)%len(p.places)]; p.at == placeAt(tried) {
		return netip.AddrPort{} // it listens on no other
	}
	return p.at
}

// dialOn sends the next handshake with server to at, found answering.
func (c *Client) dialOn(server *net.UDPAddr, at netip.AddrPort) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.dial[server.String()]; p != nil && (slices.Contains(p.places, at) || slices.Contains(p.spare, at)) {
		p.at = at
		c.keepLocked(server, p)
	}
}
