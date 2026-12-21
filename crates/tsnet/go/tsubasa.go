package main

// #include "cts.h"
import "C"

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/relay"
	"github.com/AFK-in-RL/tsubasa/streamconn"
)

type tsubasaConfig struct {
	Servers        []string `json:"servers"`
	Password       string   `json:"password"`
	Via            string   `json:"via"`
	Transport      string   `json:"transport"`
	Obfs           bool     `json:"obfs"`
	ObfsPrefix     string   `json:"obfs_prefix"`
	Look           string   `json:"look"`
	SNI            string   `json:"sni"`
	SkipCertVerify bool     `json:"skip_cert_verify"`
	FEC            bool     `json:"fec"`
	FECGen         int      `json:"fec_gen"`
	FECMin         int      `json:"fec_min"`
	FECTarget      float64  `json:"fec_target"`
	HARQ           bool     `json:"harq"`
	Paths          int      `json:"paths"`
	MTU            int      `json:"mtu"`
	Window         string   `json:"window"`
	Policy         string   `json:"policy"`
	Calibrate      bool     `json:"calibrate"`
	PMTU           bool     `json:"pmtu"`
	Reorder        bool     `json:"reorder"`
	CC             bool     `json:"cc"`
	CCCompete      bool     `json:"cc_compete"`
	MaxRate        string   `json:"max_rate"`
	Hop            string   `json:"hop"`
	Keepalive      string   `json:"keepalive"`
	StartTimeout   int64    `json:"start_timeout_ms"`
}

var tsubasaKeys = struct {
	sync.Mutex
	keys map[[32]byte][]byte
}{keys: make(map[[32]byte][]byte)}

func tsubasaPSK(password string) []byte {
	digest := sha256.Sum256([]byte(password))
	tsubasaKeys.Lock()
	defer tsubasaKeys.Unlock()
	if key, ok := tsubasaKeys.keys[digest]; ok {
		return key
	}
	key := crypto.DerivePSK(password)
	if len(tsubasaKeys.keys) >= 64 {
		clear(tsubasaKeys.keys)
	}
	tsubasaKeys.keys[digest] = key
	return key
}

var (
	ctbHandles sync.Map
	ctbNext    atomic.Int64
)

func ctbGet[T any](h C.int64_t) (value T) {
	if found, ok := ctbHandles.Load(int64(h)); ok {
		value, _ = found.(T)
	}
	return
}

type tsubasaClient struct {
	cb           C.ctb_callbacks
	gate         *gate
	ctx          context.Context
	cancel       context.CancelFunc
	packet       chan []byte
	packetActive atomic.Bool
	native       *relay.Client

	mu       sync.Mutex
	tcpConn  net.Conn
	children map[int64]func()
	workers  sync.WaitGroup
}

func (c *tsubasaClient) callback(call func(*C.ctb_callbacks)) {
	if c.gate.enter() {
		defer c.gate.leave()
		cb := c.cb
		call(&cb)
	}
}

func ctbText(s string) *C.char     { return (*C.char)(unsafe.Pointer(unsafe.StringData(s))) }
func ctbBytes(p []byte) *C.uint8_t { return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(p))) }

func (c *tsubasaClient) Write(p []byte) (int, error) {
	c.callback(func(cb *C.ctb_callbacks) {
		if C.ctb_verbose(cb) != 0 {
			C.ctb_event(cb, C.CTS_EVENT_DEBUG, ctbText(string(p)), C.size_t(len(p)))
		}
	})
	return len(p), nil
}

func (c *tsubasaClient) control(network, address string, socket syscall.RawConn) error {
	family, datagram := C.int32_t(4), C.int32_t(0)
	if strings.HasSuffix(network, "6") {
		family = 6
	}
	if strings.HasPrefix(network, "udp") {
		datagram = 1
	}
	var prepared error = net.ErrClosed
	err := socket.Control(func(fd uintptr) {
		c.callback(func(cb *C.ctb_callbacks) {
			if C.ctb_prepare(cb, C.int64_t(fd), family, datagram, ctbText(address), C.size_t(len(address))) == 0 {
				prepared = nil
			} else {
				prepared = errors.New("tsubasa: socket preparation failed")
			}
		})
	})
	if err != nil {
		return err
	}
	return prepared
}

func tsubasaDuration(value string) (time.Duration, error) {
	if value == "" || value == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err == nil && d < 0 {
		err = errors.New("tsubasa: negative duration")
	}
	return d, err
}

func (o tsubasaConfig) relayConfig(c *tsubasaClient) (relay.Config, time.Duration, error) {
	win, err := relay.ParseWindowIPTotal(o.Window)
	if err != nil {
		return relay.Config{}, 0, err
	}
	policy, err := relay.ParsePolicy(o.Policy)
	if err != nil {
		return relay.Config{}, 0, err
	}
	rate, err := relay.ParseRate(o.MaxRate)
	if err != nil {
		return relay.Config{}, 0, err
	}
	hop, err := tsubasaDuration(o.Hop)
	if err != nil {
		return relay.Config{}, 0, fmt.Errorf("hop: %w", err)
	}
	if o.Keepalive == "" {
		o.Keepalive = "15s"
	}
	keepalive, err := tsubasaDuration(o.Keepalive)
	if err != nil {
		return relay.Config{}, 0, fmt.Errorf("keepalive: %w", err)
	}
	if o.MTU == 0 {
		o.MTU = 1452
	}
	cfg := relay.Config{
		PSK: tsubasaPSK(o.Password), Win: win, Policy: policy, MaxWire: o.MTU,
		Obfs: o.Obfs, ObfsPrefix: o.ObfsPrefix, Look: o.Look,
		FEC: relay.FECConfig{Enabled: o.FEC, MaxGen: o.FECGen, MinRedundancy: o.FECMin,
			ResidualTarget: o.FECTarget, HARQ: o.HARQ},
		Paths: o.Paths, Calibrate: o.Calibrate, Reorder: o.Reorder,
		CC: o.CC, CCCompete: o.CCCompete, MaxRate: rate, Hop: hop,
		Control: c.control, Logger: log.New(c, "", 0),
	}
	if o.Look != "" {
		cfg.LookName = o.SNI
	}
	cfg.Calib.DiscoverMTU = o.PMTU
	return cfg, keepalive, cfg.Validate()
}

func tsubasaAddrs(values []string) ([]*net.UDPAddr, error) {
	var addrs []*net.UDPAddr
	for _, value := range values {
		addr, err := netip.ParseAddrPort(strings.TrimSpace(value))
		if err != nil {
			return nil, err
		}
		addrs = append(addrs, net.UDPAddrFromAddrPort(addr))
	}
	if len(addrs) == 0 {
		return nil, errors.New("tsubasa: at least one server is required")
	}
	return addrs, nil
}

func (c *tsubasaClient) startTCP(o tsubasaConfig, servers []*net.UDPAddr, cfg relay.Config, timeout time.Duration) error {
	var tlsConfig *tls.Config
	if o.Look == "" && (o.SNI != "" || o.SkipCertVerify) {
		tlsConfig = streamconn.ClientTLSConfig(o.SNI, o.SkipCertVerify)
	}
	dial := func(ctx context.Context) (net.Conn, error) {
		var errs []error
		for _, addr := range servers {
			try, cancel := ctx, func() {}
			if len(servers) > 1 {
				try, cancel = context.WithTimeout(ctx, 1200*time.Millisecond)
			}
			conn, err := relay.StreamDialerControl(addr.String(), tlsConfig, cfg.Control)(try)
			cancel()
			if err == nil {
				c.mu.Lock()
				if c.ctx.Err() != nil {
					c.mu.Unlock()
					_ = conn.Close()
					return nil, net.ErrClosed
				}
				c.tcpConn = conn
				c.mu.Unlock()
				return conn, nil
			}
			errs = append(errs, err)
		}
		return nil, errors.Join(errs...)
	}
	stopTimer := time.AfterFunc(timeout, c.cancel)
	client := relay.NewStreamPacketClient(c, dial, cfg)
	err := client.Start(c.ctx)
	if !stopTimer.Stop() && err == nil {
		return context.DeadlineExceeded
	}
	return err
}

func (c *tsubasaClient) start(o tsubasaConfig) error {
	if o.Password == "" {
		return errors.New("tsubasa: password is required")
	}
	if o.Via != "" {
		if o.Transport == "tcp" {
			return errors.New("tsubasa: via cannot be used over TCP")
		}
		if o.Via == o.Password {
			return errors.New("tsubasa: the relay chain needs its own password")
		}
	}
	servers, err := tsubasaAddrs(o.Servers)
	if err != nil {
		return err
	}
	cfg, keepalive, err := o.relayConfig(c)
	if err != nil {
		return err
	}
	timeout := time.Duration(o.StartTimeout) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)
	switch o.Transport {
	case "tcp":
		return c.startTCP(o, servers, cfg, timeout)
	case "auto":
		if o.Look == "tls" && o.Via == "" {
			return c.startTCP(o, servers, cfg, timeout)
		}
	case "", "udp":
	default:
		return errors.New("tsubasa: invalid transport")
	}
	ctx, cancel := context.WithCancel(c.ctx)
	defer func() {
		if c.native == nil {
			cancel()
		}
	}()
	var client *relay.Client
	if o.Via != "" {
		hop, inner := cfg, cfg
		hop.PSK = tsubasaPSK(o.Via)
		inner.MaxWire, _ = relay.CarriedSizes(cfg.MaxWire)
		client = relay.NewCarriedClientVia(c, servers, hop, inner, keepalive)
	} else {
		client = relay.NewPacketClient(c, servers, cfg, keepalive)
	}
	udpTimeout := timeout
	if o.Transport == "auto" && o.Via == "" {
		udpTimeout = max(timeout/2, time.Second)
	}
	timer := time.AfterFunc(udpTimeout, cancel)
	err = client.Start(ctx)
	if timer.Stop() && err == nil {
		c.native = client
		return nil
	}
	cancel()
	client.Wait()
	if err == nil {
		err = context.DeadlineExceeded
	}
	if o.Transport == "auto" && o.Via == "" && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		if rem := time.Until(deadline); rem > 0 {
			return c.startTCP(o, servers, cfg, rem)
		}
	}
	return err
}

func (c *tsubasaClient) ReadPacket() ([]byte, error) {
	select {
	case p := <-c.packet:
		return p, nil
	case <-c.ctx.Done():
		return nil, net.ErrClosed
	case <-time.After(100 * time.Millisecond):
		return nil, relay.ErrNoPacket
	}
}

func (c *tsubasaClient) WritePacket(p []byte) error {
	if c.packetActive.Load() {
		c.callback(func(cb *C.ctb_callbacks) { C.ctb_packet(cb, ctbBytes(p), C.size_t(len(p))) })
	}
	return nil
}

func (c *tsubasaClient) Close() error {
	c.cancel()
	return nil
}

//export ctb_start
func ctb_start(data *C.char, length C.size_t, cb *C.ctb_callbacks, why *C.char, whyLen *C.size_t) C.int64_t {
	var o tsubasaConfig
	if err := json.Unmarshal(C.GoBytes(unsafe.Pointer(data), C.int(length)), &o); err != nil {
		return refuse("tsubasa: invalid start configuration", why, whyLen)
	}
	ctx, cancel := context.WithCancel(context.Background())
	client := &tsubasaClient{cb: *cb, gate: newGate(), ctx: ctx, cancel: cancel,
		packet: make(chan []byte, txRingSlots*tunBatch), children: make(map[int64]func())}
	if err := client.start(o); err != nil {
		client.shutdown()
		return refuse(err.Error(), why, whyLen)
	}
	h := ctbNext.Add(1)
	ctbHandles.Store(h, client)
	return C.int64_t(h)
}

//export ctb_capabilities
func ctb_capabilities(h C.int64_t) C.int32_t {
	c := ctbGet[*tsubasaClient](h)
	var caps C.int32_t
	if c != nil && c.native != nil && c.ctx.Err() == nil {
		if c.native.StreamsAvailable() {
			caps |= 1
		}
		if c.native.DatagramsAvailable() {
			caps |= 2
		}
		if c.native.UDPExAvailable() {
			caps |= 4
		}
	}
	return caps
}

//export ctb_alive
func ctb_alive(h C.int64_t) C.int32_t {
	c := ctbGet[*tsubasaClient](h)
	if c == nil || c.ctx.Err() != nil {
		return 0
	}
	if c.native != nil {
		select {
		case <-c.native.WireClosed():
			return 0
		default:
		}
	}
	return 1
}

//export ctb_stop
func ctb_stop(h C.int64_t) {
	c := ctbGet[*tsubasaClient](h)
	if c == nil {
		return
	}
	c.shutdown()
	ctbHandles.Delete(int64(h))
}

func (c *tsubasaClient) shutdown() {
	c.mu.Lock()
	c.cancel()
	if c.tcpConn != nil {
		_ = c.tcpConn.Close()
		c.tcpConn = nil
	}
	for id, closeChild := range c.children {
		closeChild()
		ctbHandles.Delete(id)
	}
	clear(c.children)
	c.mu.Unlock()
	c.workers.Wait()
	if c.native != nil {
		c.native.Wait()
	}
	c.gate.close()
}

func (c *tsubasaClient) remove(h int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if closeChild, ok := c.children[h]; ok {
		closeChild()
		delete(c.children, h)
		ctbHandles.Delete(h)
	}
}

func ctbEndText(err error) string {
	if err == nil || errors.Is(err, io.EOF) {
		return ""
	}
	return err.Error()
}

//export ctb_pkt_tx
func ctb_pkt_tx(h C.int64_t, buf *C.uint8_t, length C.size_t) C.int32_t {
	c := ctbGet[*tsubasaClient](h)
	if c == nil || c.ctx.Err() != nil {
		return C.CTS_IO_CLOSED
	}
	if len(c.packet) == cap(c.packet) {
		return C.CTS_IO_AGAIN
	}
	p := C.GoBytes(unsafe.Pointer(buf), C.int(length))
	c.packetActive.Store(true)
	select {
	case c.packet <- p:
		return 0
	default:
		return C.CTS_IO_AGAIN
	}
}
