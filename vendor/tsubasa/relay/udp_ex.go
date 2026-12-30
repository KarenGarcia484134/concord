// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/ferry"
	rstream "github.com/AFK-in-RL/tsubasa/internal/stream"
	"github.com/AFK-in-RL/tsubasa/link"
)

// Concord: UDPEx uses one wildcard stream and a destination before each payload.
const MaxFragmentedDatagram = rstream.MaxFragmentedDatagram

func supportsUDPEx(l *link.Link) bool {
	return l != nil && l.Has(crypto.CapStream) && l.Has(crypto.CapDatagram) && l.Has(crypto.CapUDPEx)
}

func (c *Client) UDPExAvailable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return supportsUDPEx(c.link)
}

type FullConeFlow interface {
	SendTo(addr string, p []byte) error
	ReadFrom() (string, []byte, error)
	SetReadDeadline(time.Time) error
	Close() error
}

type addressedFlow struct{ *rstream.Stream }

func (c *Client) OpenUDPFullCone() (FullConeFlow, error) {
	if !c.UDPExAvailable() {
		return nil, ErrNoStreams
	}
	cs := c.streamConn()
	if cs == nil || !cs.udpEx {
		return nil, ErrNoStreams
	}
	str, err := cs.conn.Open(udpPrefix + "*")
	if err != nil {
		return nil, err
	}
	return addressedFlow{str}, nil
}

var errAddressedDatagram = errors.New("relay: invalid UDP destination")

func (f addressedFlow) SendTo(addr string, p []byte) error {
	if len(p) > MaxFragmentedDatagram {
		return ErrDatagramTooLarge
	}
	if len(addr) == 0 || len(addr) > 255 {
		return errAddressedDatagram
	}
	wire := make([]byte, 1+len(addr)+len(p))
	wire[0] = byte(len(addr))
	copy(wire[1:], addr)
	copy(wire[1+len(addr):], p)
	return f.SendDatagram(wire)
}

func (f addressedFlow) ReadFrom() (string, []byte, error) {
	for {
		p, err := f.ReadDatagram()
		if err != nil {
			return "", nil, err
		}
		if addr, data := splitAddressed(p); addr != "" {
			return addr, data, nil
		}
	}
}

func splitAddressed(p []byte) (string, []byte) {
	if len(p) == 0 || p[0] == 0 || int(p[0]) >= len(p) {
		return "", nil
	}
	end := 1 + int(p[0])
	if len(p)-end > MaxFragmentedDatagram {
		return "", nil
	}
	return string(p[1:end]), p[end:]
}

type fullConeSocket struct {
	*net.UDPConn
	server *Server
}

func (s *Server) openFullCone(context.Context, string) (net.Conn, error) {
	wire, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, err
	}
	return &fullConeSocket{UDPConn: wire, server: s}, nil
}

func (w *fullConeSocket) WaitRead() bool { return ferry.Wait(w.UDPConn) }

func (w *fullConeSocket) Read(p []byte) (int, error) {
	const head = 256
	n, addr, err := w.ReadFromUDP(p[head:])
	if err != nil {
		return 0, err
	}
	peer := addr.AddrPort()
	address := netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port()).String()
	end := 1 + len(address)
	copy(p[end:], p[head:head+n])
	p[0] = byte(len(address))
	copy(p[1:], address)
	return end + n, nil
}

func (w *fullConeSocket) Write(p []byte) (int, error) {
	addr, data := splitAddressed(p)
	if addr == "" {
		return 0, errAddressedDatagram
	}
	dst, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return 0, err
	}
	if dst.IP == nil || dst.Port <= 0 || dst.Port > 65535 {
		return 0, errAddressedDatagram
	}
	ip, ok := netip.AddrFromSlice(dst.IP)
	if !ok {
		return 0, errAddressedDatagram
	}
	ap := netip.AddrPortFrom(ip.Unmap(), uint16(dst.Port))
	if err := w.server.refuseTarget("udp", ap.String(), nil); err != nil {
		return 0, err
	}
	target := &net.UDPAddr{IP: ap.Addr().AsSlice(), Port: dst.Port, Zone: dst.Zone}
	if _, err := w.WriteToUDP(data, target); err != nil {
		return 0, err
	}
	return len(p), nil
}
