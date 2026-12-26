//go:build ctstest

package main

// #include "cts.h"
// static int32_t ctb_allow(void *user, int64_t fd, int32_t family, int32_t dgram, const char *addr, size_t len) {
//     return 0;
// }
// static int32_t ctb_quiet(void *user) { return 0; }
// static ctb_callbacks ctb_test_callbacks(void) {
//     return (ctb_callbacks){.prepare_socket = ctb_allow, .verbose = ctb_quiet};
// }
import "C"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"
)

const testTsubasaPassword = "concord loopback test"

type tsubasaFixture struct {
	relay  string
	tcp    string
	udp    string
	udpAlt string
	close  func()
}

func testTsubasaAddr() (net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
			return ip.To4(), nil
		}
	}
	return nil, errors.New("the relay fixture needs a local IPv4 address outside 127.0.0.0/8")
}

func startTsubasaFixture(look string, legacy bool) (*tsubasaFixture, error) {
	ip, err := testTsubasaAddr()
	if err != nil {
		return nil, err
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip})
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		listener.Close()
		return nil, err
	}
	udpAlt, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		listener.Close()
		udp.Close()
		return nil, err
	}
	wire, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		listener.Close()
		udp.Close()
		udpAlt.Close()
		return nil, err
	}
	cfg := relay.Config{PSK: tsubasaPSK(testTsubasaPassword), Streams: true, MaxWire: 1452,
		FEC: relay.FECConfig{Enabled: true, HARQ: true}, Obfs: look == "", Look: look}
	if cfg.Obfs {
		cfg.ObfsPrefix = "tls"
	}
	if legacy {
		cfg.Dial = (&net.Dialer{}).DialContext
	}
	server := relay.NewServer(wire, udp.LocalAddr().(*net.UDPAddr), cfg)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = server.Run(ctx) })
	wg.Go(func() {
		for {
			conn, err := listener.AcceptTCP()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				_, _ = io.Copy(conn, conn)
			})
		}
	})
	for _, dst := range []*net.UDPConn{udp, udpAlt} {
		wg.Go(func() {
			buf := make([]byte, 65535)
			for {
				n, from, err := dst.ReadFromUDP(buf)
				if err != nil {
					return
				}
				_, _ = dst.WriteToUDP(buf[:n], from)
			}
		})
	}
	return &tsubasaFixture{wire.LocalAddr().String(), listener.Addr().String(), udp.LocalAddr().String(), udpAlt.LocalAddr().String(), func() {
		cancel()
		_ = listener.Close()
		_ = udp.Close()
		_ = udpAlt.Close()
		_ = wire.Close()
		wg.Wait()
	}}, nil
}

func startTestTsubasaClient(f *tsubasaFixture, look string) (*tsubasaClient, error) {
	ctx, cancel := context.WithCancel(context.Background())
	client := &tsubasaClient{cb: C.ctb_test_callbacks(), gate: newGate(), ctx: ctx, cancel: cancel,
		packet: make(chan []byte, 1), children: make(map[int64]func())}
	config := tsubasaConfig{Servers: []string{f.relay}, Password: testTsubasaPassword, Transport: "udp",
		Obfs: look == "", Look: look, SNI: "example.com", FEC: true, HARQ: true,
		StartTimeout: (10 * time.Second).Milliseconds()}
	if config.Obfs {
		config.ObfsPrefix = "tls"
	}
	if err := client.start(config); err != nil {
		cancel()
		return nil, err
	}
	return client, nil
}

//export ctbt_server_start
func ctbt_server_start(mode C.int32_t, out *C.char, length *C.size_t) C.int64_t {
	look := ""
	if mode == 1 {
		look = "quic"
	}
	f, err := startTsubasaFixture(look, mode == 2)
	if err != nil {
		return refuse(err.Error(), out, length)
	}
	_ = refuse(strings.Join([]string{f.relay, f.tcp, f.udp, f.udpAlt}, " "), out, length)
	id := ctbNext.Add(1)
	ctbHandles.Store(id, f)
	return C.int64_t(id)
}

//export ctbt_server_stop
func ctbt_server_stop(id C.int64_t) {
	f := ctbGet[*tsubasaFixture](id)
	if f != nil {
		ctbHandles.Delete(int64(id))
		f.close()
	}
}

func stopTestTsubasaClient(c *tsubasaClient) error {
	h := ctbNext.Add(1)
	ctbHandles.Store(h, c)
	ctb_stop(C.int64_t(h))
	if ctb_alive(C.int64_t(h)) != 0 {
		return fmt.Errorf("client %d still alive after stop", h)
	}
	return nil
}

//export ctbt_packet_server
func ctbt_packet_server(port C.int32_t, out *C.char, length *C.size_t) C.int64_t {
	loopback := net.IPv4(127, 0, 0, 1)
	wire, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback})
	if err != nil {
		return refuse(err.Error(), out, length)
	}
	cfg := relay.Config{PSK: tsubasaPSK(testTsubasaPassword), MaxWire: 1452, Streams: false}
	server := relay.NewServer(wire, &net.UDPAddr{IP: loopback, Port: int(port)}, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Run(ctx)
	}()
	closeServer := func() {
		cancel()
		_ = wire.Close()
		<-done
	}
	id := ctbNext.Add(1)
	ctbHandles.Store(id, &tsubasaFixture{close: closeServer})
	_ = refuse(wire.LocalAddr().String(), out, length)
	return C.int64_t(id)
}
