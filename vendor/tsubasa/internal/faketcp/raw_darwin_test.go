// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !ios

package faketcp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/AFK-in-RL/tsubasa/checksum"
	"golang.org/x/sys/unix"
)

// played is a server on a cable that ends in this Mac: a pair of interfaces, one of which is the
// network, and what is on it is read and written as frames.
type played struct {
	resets atomic.Int32 // that this Mac has sent it
}

// playServer has got called with each datagram that comes, and with what answers the one who sent it.
func playServer(t *testing.T, network string, client, server net.HardwareAddr, at netip.AddrPort, got func(from uint16, data []byte, say func([]byte))) *played {
	t.Helper()
	fd := -1
	for i := 0; ; i++ {
		var err error
		if fd, err = unix.Open(fmt.Sprintf("/dev/bpf%d", i), unix.O_RDWR|unix.O_CLOEXEC, 0); err == nil {
			break
		} else if err != unix.EBUSY {
			t.Fatal(err)
		}
	}
	n, err := syscall.SetBpfBuflen(fd, captureRoom)
	if err = errors.Join(err, syscall.SetBpfInterface(fd, network), syscall.SetBpfImmediate(fd, 1), syscall.SetBpfHeadercmpl(fd, 1), unix.IoctlSetPointerInt(fd, unix.BIOCSSEESENT, 0),
		syscall.SetBpfTimeout(fd, &syscall.Timeval{Usec: 100_000})); err != nil {
		t.Fatal(err)
	}
	p, end, done := &played{}, make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(end); <-done; _ = unix.Close(fd) })
	kind := []byte{8, 0}
	if at.Addr().Is6() {
		kind = []byte{0x86, 0xdd}
	}
	head := append(append(append([]byte{}, client...), server...), kind...)
	put := func(frame []byte) {
		if _, err := unix.Write(fd, frame); err != nil && err != unix.ENOBUFS {
			t.Error(err)
		}
	}
	send := func(pkt []byte) {
		if len(pkt) > 0 {
			put(append(head[:14:14], pkt...))
		}
	}
	go func() {
		defer close(done)
		peers := map[uint16]*Endpoint{}
		for buf := make([]byte, n); ; {
			select {
			case <-end:
				return
			default:
			}
			n, err := unix.Read(fd, buf)
			if err != nil && err != unix.EINTR {
				t.Error(err)
				return
			}
			for left := buf[:max(n, 0)]; len(left) > 0; {
				h := (*unix.BpfHdr)(unsafe.Pointer(&left[0]))
				to := int(h.Hdrlen) + int(h.Caplen)
				frame := left[h.Hdrlen:to]
				left = left[min((to+3)&^3, len(left)):]
				if answer := whoHas(frame, server, at.Addr()); answer != nil {
					put(answer)
					continue
				}
				seg, err := parsePacket(frame[14:])
				if err != nil || seg.dstPort != at.Port() || seg.dstIP != at.Addr() {
					continue
				}
				switch e := peers[seg.srcPort]; {
				case seg.flags&flagRST != 0:
					p.resets.Add(1)
				case seg.flags&flagSYN != 0:
					mss := mssTo(seg.srcIP)
					send(buildPacket(segment{srcIP: seg.dstIP, dstIP: seg.srcIP, srcPort: seg.dstPort, dstPort: seg.srcPort, seq: 5000, ack: seg.seq + 1, flags: flagSYN | flagACK,
						options: []byte{2, 4, byte(mss >> 8), byte(mss), 1, 1, 4, 2, 1, 3, 3, 7}, window: uint16(whole(65535, mss)), ttl: 64}))
					e = NewEndpoint(seg.dstIP, seg.dstPort, seg.srcIP, seg.srcPort, 5001)
					e.isServer, e.st, e.rcvSeq, e.theirs, e.own, e.hops = true, stateEstab, seg.seq+1, dialerScale, 7, 64
					e.win = whole(e.synWindow(), 1<<7)
					peers[seg.srcPort] = e
				case e != nil:
					reply, data := e.take(seg)
					if send(reply); len(data) > 0 {
						got(seg.srcPort, data, func(d []byte) { send(e.Seal(d)) })
					}
				}
			}
		}
	}()
	return p
}

// whoHas is the answer to who asks on the cable for the address at, by ARP or as IPv6 does.
func whoHas(f []byte, server net.HardwareAddr, at netip.Addr) []byte {
	a := at.AsSlice()
	switch {
	case at.Is4() && len(f) >= 42 && f[12] == 8 && f[13] == 6 && f[21] == 1 && bytes.Equal(f[38:42], a):
		return slices.Concat(f[6:12], server, []byte{8, 6, 0, 1, 8, 0, 6, 4, 0, 2}, server, a, f[22:32])
	case at.Is6() && len(f) >= 78 && f[20] == 58 && f[54] == 135 && bytes.Equal(f[62:78], a) && f[22] != 0:
		addrs := slices.Concat(a, f[22:38])
		icmp := slices.Concat([]byte{136, 0, 0, 0, 0x60, 0, 0, 0}, a, []byte{2, 1}, server)
		binary.BigEndian.PutUint16(icmp[2:], checksum.Of(58+32, addrs, icmp))
		return slices.Concat(f[6:12], server, []byte{0x86, 0xdd, 0x60, 0, 0, 0, 0, 32, 58, 255}, addrs, icmp)
	}
	return nil
}

// A wire from a Mac to a server: the handshake, datagrams both ways as they were, a read that has a
// deadline and one that is ended by Close; and the Mac's own TCP sends no RST into it.
func TestAWireOnMacOS(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	sh := func(script string) {
		t.Helper()
		if out, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", script, err, out)
		}
	}
	sh("ifconfig feth77 create && ifconfig feth78 create && ifconfig feth77 peer feth78 && ifconfig feth77 inet 192.0.2.1/24 up && ifconfig feth78 up && ifconfig feth77 inet6 2001:db8:77::1/64")
	defer sh("ifconfig feth77 destroy; ifconfig feth78 destroy")
	mac := func(name string) net.HardwareAddr {
		i, err := net.InterfaceByName(name)
		if err != nil {
			t.Fatal(err)
		}
		return i.HardwareAddr
	}
	client, server := mac("feth77"), mac("feth78")
	time.Sleep(2 * time.Second) // it looks first whether anybody has its address for IPv6
	files := func() int { d, _ := os.ReadDir("/dev/fd"); return len(d) }
	before := files()
	for _, c := range [][2]string{{"192.0.2.1", "192.0.2.2:15300"}, {"2001:db8:77::1", "[2001:db8:77::2]:15300"}} {
		here, there := netip.MustParseAddr(c[0]), netip.MustParseAddrPort(c[1])
		t.Run(here.String(), func(t *testing.T) {
			p := playServer(t, "feth78", client, server, there, func(_ uint16, data []byte, say func([]byte)) { say(data) })
			w, err := Dial(here, 50123, there, nil, 1000, 3*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Dial(here, 50123, there, nil, 1000, time.Second); !errors.Is(err, ErrPortUsed) {
				t.Errorf("a second wire by the port: %v", err)
			}
			buf := make([]byte, 2000)
			for i := range 2000 {
				d := make([]byte, 1+rand.N(mssTo(here)))
				for k := range d {
					d[k] = byte(i + k)
				}
				if _, err := w.Write(d); err != nil {
					t.Fatal(err)
				}
				_ = w.SetReadDeadline(time.Now().Add(2 * time.Second))
				if n, err := w.Read(buf); err != nil || !bytes.Equal(buf[:n], d) {
					t.Fatalf("datagram %d of %d bytes: %d came back, %v", i, len(d), n, err)
				}
			}
			if _, err := w.Write(make([]byte, 1500)); !errors.Is(err, unix.EMSGSIZE) {
				t.Errorf("a packet that is too long for the cable: %v", err)
			}
			for range 100 { // what is there already is taken in without a wait
				_, _ = w.Write(buf[:1000])
			}
			time.Sleep(100 * time.Millisecond)
			w.(*Conn).Arrived()
			began := time.Now()
			_ = w.SetReadDeadline(began.Add(50 * time.Millisecond))
			if _, err := w.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(began) < 40*time.Millisecond || time.Since(began) > time.Second {
				t.Errorf("a read with a deadline of 50 ms ends after %v with %v", time.Since(began), err)
			}
			if n := p.resets.Load(); n != 0 {
				t.Errorf("the Mac has sent %d RST into it", n)
			}
			_ = w.SetReadDeadline(time.Time{})
			ended := make(chan error, 1)
			go func() { _, err := w.Read(buf); ended <- err }()
			time.Sleep(50 * time.Millisecond)
			_ = w.Close()
			select {
			case err := <-ended:
				if err == nil {
					t.Error("a read of a wire that is closed has something")
				}
			case <-time.After(time.Second):
				t.Error("a read goes on that waited as the wire was closed")
			}
			_ = w.SetReadDeadline(time.Now())
			if _, err := w.Write([]byte("?")); err == nil {
				t.Error("a wire that is closed is written to")
			}
			time.Sleep(200 * time.Millisecond)
			if n := p.resets.Load(); n != 1 {
				t.Errorf("Close has sent %d RST, not one", n)
			}
		})
	}
	if after := files(); after != before {
		t.Errorf("%d files are open, and %d were before", after, before)
	}
}
