// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
)

// Concord: two destinations see the same server socket with a 3500-byte datagram.
func TestFullConeKeepsThePortAcrossTargets(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var ip net.IP
	for _, a := range addrs {
		addr, _, err := net.ParseCIDR(a.String())
		if err == nil && addr.To4() != nil && addr.IsGlobalUnicast() {
			ip = addr
			break
		}
	}
	if ip == nil {
		t.Skip("needs a non-loopback IPv4 address")
	}
	client := udpExtensionPair(t, nil)
	flow, err := client.OpenUDPFullCone()
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Close()
	var sourcePort int
	for _, size := range []int{1450, 3500} {
		dst, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
		if err != nil {
			t.Fatal(err)
		}
		defer dst.Close()
		payload := bytes.Repeat([]byte{1, 3, 5}, (size+2)/3)[:size]
		if err := flow.SendTo(dst.LocalAddr().String(), payload); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(4 * time.Second)
		_ = dst.SetReadDeadline(deadline)
		got := make([]byte, size+1)
		n, source, err := dst.ReadFromUDP(got)
		if err != nil || !bytes.Equal(got[:n], payload) {
			t.Fatalf("destination received %d bytes: %v", n, err)
		}
		if _, err := dst.WriteToUDP(payload, source); err != nil {
			t.Fatal(err)
		}
		_ = flow.SetReadDeadline(deadline)
		from, echo, err := flow.ReadFrom()
		peer, parseErr := netip.ParseAddrPort(from)
		if err != nil || parseErr != nil || int(peer.Port()) != dst.LocalAddr().(*net.UDPAddr).Port ||
			!bytes.Equal(echo, payload) {
			t.Fatalf("reply from %q, want %q (relay %v); %d bytes: %v", from, dst.LocalAddr(), source, len(echo), err)
		}
		if peer.Addr().IsUnspecified() {
			t.Log("host rewrote the local UDP endpoints; source-port comparison is unavailable")
			continue
		}
		if from != dst.LocalAddr().String() || sourcePort != 0 && sourcePort != source.Port {
			t.Fatalf("reply from %q, want %q; source port %d, previous %d", from, dst.LocalAddr(), source.Port, sourcePort)
		}
		sourcePort = source.Port
	}
}

func TestUDPExFallsBackWhenPeerOmitsCapability(t *testing.T) {
	echo := startEcho(t.Context(), t)
	client := udpExtensionPair(t, func(cfg *Config) {
		// Concord: neither hop reports nor the 312 capability imply UDPEx.
		cfg.relays = true
		cfg.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dial net.Dialer
			return dial.DialContext(ctx, network, echo.String())
		}
	})
	l := client.currentLink()
	if !l.PeerAnnounced(crypto.CapHops) || !l.PeerAnnounced(crypto.Cap312) || client.UDPExAvailable() {
		t.Fatal("peer must announce CapHops and Cap312 without negotiating UDPEx")
	}
	if _, err := client.OpenUDPFullCone(); !errors.Is(err, ErrNoStreams) {
		t.Fatalf("wildcard open: %v", err)
	}
	flow, err := client.OpenUDP("legacy.test:53")
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Close()
	if err := flow.SendDatagram([]byte("legacy")); err != nil {
		t.Fatal(err)
	}
	_ = flow.SetReadDeadline(time.Now().Add(3 * time.Second))
	if got, err := flow.ReadDatagram(); err != nil || string(got) != "legacy" {
		t.Fatalf("legacy echo: %q, %v", got, err)
	}
}

func TestFullConeRejectsLocalAndUnspecifiedTargets(t *testing.T) {
	wire := udpListen(t)
	defer wire.Close()
	server := NewServer(wire, wire.LocalAddr().(*net.UDPAddr), Config{PSK: crypto.DerivePSK("udp guard"), MaxWire: 1452, Streams: true})
	conn, err := server.openFullCone(t.Context(), "*")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, target := range []string{":53", "0.0.0.0:53", "[::]:53", "127.0.0.1:53", "[::1]:53"} {
		wirePkt := append([]byte{byte(len(target))}, []byte(target)...)
		wirePkt = append(wirePkt, "ping"...)
		if _, err := conn.Write(wirePkt); err == nil {
			t.Fatalf("expected target %q to be refused", target)
		}
	}
}

func TestFullConeSurvivesHoldAndGoOn(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var ip net.IP
	for _, a := range addrs {
		addr, _, err := net.ParseCIDR(a.String())
		if err == nil && addr.To4() != nil && addr.IsGlobalUnicast() {
			ip = addr
			break
		}
	}
	if ip == nil {
		t.Skip("needs a non-loopback IPv4 address")
	}
	dst, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	cfg := Config{PSK: crypto.DerivePSK("udp hold test"), MaxWire: 1452, Streams: true}
	serverWire, clientWire := udpListen(t), udpListen(t)
	defer serverWire.Close()
	defer clientWire.Close()

	ctx1, cancel1 := context.WithCancel(t.Context())
	s1 := NewServer(serverWire, startEcho(ctx1, t), cfg)
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		_ = s1.Run(ctx1)
	}()

	client := NewClient(clientWire, serverWire.LocalAddr().(*net.UDPAddr), cfg, 0)
	if err := client.Start(t.Context()); err != nil {
		cancel1()
		t.Fatal(err)
	}
	firstLink := client.currentLink()
	flow, err := client.OpenUDPFullCone()
	if err != nil {
		cancel1()
		t.Fatal(err)
	}
	defer flow.Close()

	echo := func(payload []byte) {
		t.Helper()
		if err := flow.SendTo(dst.LocalAddr().String(), payload); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(4 * time.Second)
		_ = dst.SetReadDeadline(deadline)
		got := make([]byte, len(payload)+1)
		n, source, err := dst.ReadFromUDP(got)
		if err != nil || !bytes.Equal(got[:n], payload) {
			t.Fatalf("destination received %d bytes: %v", n, err)
		}
		if _, err := dst.WriteToUDP(payload, source); err != nil {
			t.Fatal(err)
		}
		_ = flow.SetReadDeadline(deadline)
		from, reply, err := flow.ReadFrom()
		peer, parseErr := netip.ParseAddrPort(from)
		if err != nil || parseErr != nil || int(peer.Port()) != dst.LocalAddr().(*net.UDPAddr).Port ||
			!bytes.Equal(reply, payload) {
			t.Fatalf("reply from %q: %v", from, err)
		}
	}

	echo([]byte("before-hold"))
	held, socks := s1.Hold()
	cancel1()
	<-done1

	s2 := NewServer(serverWire, startEcho(t.Context(), t), cfg)
	s2.GoOn(held, socks, func() {})
	go s2.Run(t.Context())
	deadline := time.Now().Add(4 * time.Second)
	for client.currentLink() == firstLink {
		if !time.Now().Before(deadline) {
			t.Fatal("client did not reconnect after GoOn")
		}
		time.Sleep(10 * time.Millisecond)
	}
	echo(bytes.Repeat([]byte{7, 9}, 1000))
}

func udpExtensionPair(t *testing.T, change func(*Config)) *Client {
	t.Helper()
	ctx := t.Context()
	serverWire, clientWire := udpListen(t), udpListen(t)
	t.Cleanup(func() { serverWire.Close(); clientWire.Close() })
	cfg := Config{PSK: crypto.DerivePSK("udp extension test"), MaxWire: 1452, Streams: true}
	clientCfg := cfg
	if change != nil {
		change(&cfg)
	}
	server := NewServer(serverWire, startEcho(ctx, t), cfg)
	go server.Run(ctx)
	client := NewClient(clientWire, serverWire.LocalAddr().(*net.UDPAddr), clientCfg, 0)
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return client
}
