package main

// #include "cts.h"
import "C"

import (
	"errors"
	"io"
	"net"
	"sync"
	"unsafe"

	"github.com/AFK-in-RL/tsubasa/relay"
)

type tsubasaStream struct {
	client *tsubasaClient
	id     int64
	conn   net.Conn
	done   chan struct{}
	rxWake chan struct{}
	txWake chan struct{}

	mu       sync.Mutex
	tx       []byte
	busy     bool
	waiting  bool
	finish   bool
	finished bool
	writeErr error
}

func ctbSignal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *tsubasaStream) close() {
	close(s.done)
	_ = s.conn.Close()
}

func (s *tsubasaStream) rx() {
	defer s.client.workers.Done()
	buf := make([]byte, 32*1024) // io.Copy's default copy buffer
	var err error
	for err == nil {
		var n int
		n, err = s.conn.Read(buf)
		for p := buf[:n]; len(p) != 0; {
			accepted := int64(C.CTS_IO_CLOSED)
			s.client.callback(func(cb *C.ctb_callbacks) {
				accepted = int64(C.ctb_rx(cb, C.int64_t(s.id), ctbBytes(p), C.size_t(len(p))))
			})
			switch {
			case accepted > 0 && accepted <= int64(len(p)):
				p = p[accepted:]
			case accepted == C.CTS_IO_AGAIN:
				select {
				case <-s.done:
					return
				case <-s.rxWake:
				}
			default:
				return
			}
		}
	}
	text := ctbEndText(err)
	s.client.callback(func(cb *C.ctb_callbacks) {
		C.ctb_rx_end(cb, C.int64_t(s.id), ctbText(text), C.size_t(len(text)))
	})
}

func (s *tsubasaStream) txPump() {
	defer s.client.workers.Done()
	for {
		select {
		case <-s.done:
			return
		case <-s.txWake:
		}
		s.mu.Lock()
		p := s.tx
		finish := s.finish && len(p) == 0
		s.mu.Unlock()
		var err error
		if finish {
			err = s.conn.(interface{ CloseWrite() error }).CloseWrite()
		} else {
			var n int
			n, err = s.conn.Write(p)
			if err == nil && n != len(p) {
				err = io.ErrShortWrite
			}
		}
		s.mu.Lock()
		s.tx = nil
		s.busy, s.finished, s.writeErr = false, finish, err
		more := s.finish && !finish && err == nil
		waiting := s.waiting
		s.waiting = false
		s.mu.Unlock()
		if waiting {
			s.client.callback(func(cb *C.ctb_callbacks) { C.ctb_tx_ready(cb, C.int64_t(s.id)) })
		}
		if finish || err != nil {
			return
		}
		if more {
			ctbSignal(s.txWake)
		}
	}
}

func (s *tsubasaStream) writeStatus() int64 {
	select {
	case <-s.done:
		return C.CTS_IO_CLOSED
	default:
	}
	if s.writeErr != nil {
		return C.CTS_IO_FAILED
	}
	return 0
}

func (s *tsubasaStream) write(p []byte) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status := s.writeStatus(); status != 0 {
		return status
	}
	if s.busy {
		s.waiting = true
		return C.CTS_IO_AGAIN
	}
	if len(p) == 0 {
		return 0
	}
	if s.finish {
		return C.CTS_IO_CLOSED
	}
	p = p[:min(len(p), 32*1024)]
	s.tx, s.busy = append([]byte(nil), p...), true
	ctbSignal(s.txWake)
	return int64(len(p))
}

func (s *tsubasaStream) closeWrite() int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status := s.writeStatus(); status != 0 {
		return int32(status)
	}
	if s.finished {
		return 0
	}
	if !s.finish {
		s.finish = true
		if !s.busy {
			ctbSignal(s.txWake)
		}
	}
	s.waiting = true
	return C.CTS_IO_AGAIN
}

//export ctb_stream_open
func ctb_stream_open(h C.int64_t, addr *C.char, length C.size_t, id C.int64_t, why *C.char, whyLen *C.size_t) C.int64_t {
	c := ctbGet[*tsubasaClient](h)
	if c == nil || c.native == nil {
		return refuse("tsubasa: native streams unavailable", why, whyLen)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return refuse("tsubasa: client stopped", why, whyLen)
	}
	conn, err := c.native.OpenStream(C.GoStringN(addr, C.int(length)))
	if err != nil {
		return refuse(err.Error(), why, whyLen)
	}
	s := &tsubasaStream{client: c, id: int64(id), conn: conn, done: make(chan struct{}),
		rxWake: make(chan struct{}, 1), txWake: make(chan struct{}, 1)}
	handle := ctbNext.Add(1)
	ctbHandles.Store(handle, s)
	c.children[handle] = s.close
	c.workers.Add(2)
	go s.rx()
	go s.txPump()
	return C.int64_t(handle)
}

//export ctb_stream_write
func ctb_stream_write(h C.int64_t, buf *C.uint8_t, length C.size_t) C.int64_t {
	if s := ctbGet[*tsubasaStream](h); s != nil {
		return C.int64_t(s.write(unsafe.Slice((*byte)(unsafe.Pointer(buf)), int(length))))
	}
	return C.CTS_IO_CLOSED
}

//export ctb_stream_close_write
func ctb_stream_close_write(h C.int64_t) C.int32_t {
	if s := ctbGet[*tsubasaStream](h); s != nil {
		return C.int32_t(s.closeWrite())
	}
	return C.CTS_IO_CLOSED
}

//export ctb_stream_rx_ready
func ctb_stream_rx_ready(h C.int64_t) {
	if s := ctbGet[*tsubasaStream](h); s != nil {
		ctbSignal(s.rxWake)
	}
}

//export ctb_stream_close
func ctb_stream_close(h C.int64_t) {
	if s := ctbGet[*tsubasaStream](h); s != nil {
		s.client.remove(int64(h))
	}
}

type tsubasaUDP struct {
	client *tsubasaClient
	flow   relay.DatagramFlow
}

func (u *tsubasaUDP) rx(id C.int64_t) {
	defer u.client.workers.Done()
	for {
		p, err := u.flow.ReadDatagram()
		if err != nil {
			text := ctbEndText(err)
			u.client.callback(func(cb *C.ctb_callbacks) {
				C.ctb_datagram_end(cb, id, ctbText(text), C.size_t(len(text)))
			})
			return
		}
		u.client.callback(func(cb *C.ctb_callbacks) { C.ctb_datagram(cb, id, ctbBytes(p), C.size_t(len(p))) })
	}
}

//export ctb_udp_open
func ctb_udp_open(h C.int64_t, addr *C.char, length C.size_t, id C.int64_t, why *C.char, whyLen *C.size_t) C.int64_t {
	c := ctbGet[*tsubasaClient](h)
	if c == nil || c.native == nil {
		return refuse("tsubasa: native datagrams unavailable", why, whyLen)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return refuse("tsubasa: client stopped", why, whyLen)
	}
	flow, err := c.native.OpenUDP(C.GoStringN(addr, C.int(length)))
	if err != nil {
		return refuse(err.Error(), why, whyLen)
	}
	u := &tsubasaUDP{c, flow}
	handle := ctbNext.Add(1)
	ctbHandles.Store(handle, u)
	c.children[handle] = func() { _ = flow.Close() }
	c.workers.Add(1)
	go u.rx(id)
	return C.int64_t(handle)
}

//export ctb_udp_send
func ctb_udp_send(h C.int64_t, buf *C.uint8_t, length C.size_t) C.int32_t {
	u := ctbGet[*tsubasaUDP](h)
	if u == nil {
		return C.CTS_IO_CLOSED
	}
	if err := u.flow.SendDatagram(unsafe.Slice((*byte)(unsafe.Pointer(buf)), int(length))); err != nil {
		if errors.Is(err, relay.ErrDatagramTooLarge) {
			return 0
		}
		if errors.Is(err, net.ErrClosed) {
			return C.CTS_IO_CLOSED
		}
		return C.CTS_IO_FAILED
	}
	return 0
}

//export ctb_udp_close
func ctb_udp_close(h C.int64_t) {
	if u := ctbGet[*tsubasaUDP](h); u != nil {
		u.client.remove(int64(h))
	}
}
