// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"log"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/link"
	"github.com/AFK-in-RL/tsubasa/news"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

type tendWire struct{ wrote chan struct{} }

func (tendWire) Read([]byte) (int, error)        { return 0, os.ErrDeadlineExceeded }
func (tendWire) SetReadDeadline(time.Time) error { return nil }
func (tendWire) Close() error                    { return nil }
func (w tendWire) Write(b []byte) (int, error) {
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return len(b), nil
}

type logHook func([]byte)

func (f logHook) Write(p []byte) (int, error) { f(p); return len(p), nil }

func TestTendWakesOnPathNewsAfterStateCheck(t *testing.T) {
	var psk [crypto.PSKSize]byte
	psk[0] = 41
	caps := crypto.CapStream | crypto.Cap312 | crypto.CapCredit
	init, _ := crypto.NewInitiator(psk[:])
	init.Announce(caps)
	resp := crypto.NewResponder(psk[:])
	resp.Announce(caps)
	hello, _ := init.Hello()
	ans, srvSess, err := resp.Accept(hello)
	if err != nil {
		t.Fatal(err)
	}
	cliSess, err := init.Finish(ans)
	if err != nil {
		t.Fatal(err)
	}
	l, err := link.New(cliSess, sizing.Window{}, 1200, sizing.PadUp)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := link.New(srvSess, sizing.Window{}, 1200, sizing.PadUp)
	if err != nil {
		t.Fatal(err)
	}
	l.WantReports(link.ReportEvery)
	l.OpenPath(1)
	l.Credit(0, 100)
	l.Credit(1, 100)

	var trigOnce, advOnce sync.Once
	triggered, advanced, wrote := make(chan struct{}), make(chan struct{}), make(chan struct{}, 8)
	defer l.OnReport(func() {
		select {
		case <-triggered:
			advOnce.Do(func() { close(advanced) })
		default:
		}
	})()
	newsEv := new(news.News)
	cfg := Config{
		PSK: psk[:], Sites: new(Sites), News: newsEv,
		Logger: log.New(logHook(func(p []byte) {
			if bytes.Contains(p, []byte("paths (")) {
				trigOnce.Do(func() { l.Mark(0, 1, false); _ = l.HereOn(0); close(triggered) })
			}
		}), "", 0),
	}
	fsCfg := cfg
	fsCfg.choice = choice{trial: 1}
	fs := &flowState{to: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443}, link: l, path: 0, cfg: fsCfg}
	mw := newMultiWire(stated{wireConn: tendWire{wrote: wrote}, st: fs}, nil)
	defer mw.Close()
	c := newClient(nil, nil, cfg, 0)
	c.link, c.tun, c.sessionOf = l, mw, "127.0.0.1:443"

	newsCh := newsEv.Next()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.tend(ctx) }()
	defer func() { cancel(); <-done }()
	wait := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(300 * time.Millisecond):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	wait(triggered, "state check")
	wait(newsCh, "PathNews wakeup")
	wait(advanced, "FlowDue handling")
	if fs.config().trial != 0 || l.FlowDue(0) {
		t.Fatalf("goOn did not consume FlowDue: trial=%d due=%v", fs.config().trial, l.FlowDue(0))
	}
	for len(wrote) > 0 {
		<-wrote
	}
	if _, err := l.Decode(srv.KeepaliveOn(0)); err != nil {
		t.Fatal(err)
	}
	l.By(time.Now())
	wait(wrote, "post-Round alarm write")
}
