// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

type discardRunWire struct{}

func (discardRunWire) Read([]byte) (int, error)        { return 0, nil }
func (discardRunWire) Write(p []byte) (int, error)     { return len(p), nil }
func (discardRunWire) SetReadDeadline(time.Time) error { return nil }
func (discardRunWire) Close() error                    { return nil }

func TestConfigLogf(t *testing.T) {
	var buf bytes.Buffer
	cfg := Config{Logger: log.New(&buf, "", 0)}
	logFn, noteFn := cfg.logf, cfg.notef
	logFn("a %d", 1)
	noteFn("b %d", 2)
	if got := buf.String(); !strings.Contains(got, "a 1") || !strings.Contains(got, "b 2") {
		t.Fatalf("got %q", got)
	}
}

func BenchmarkSendRun(b *testing.B) {
	c := newClient(nil, nil, Config{MaxWire: 1452}, 0)
	c.joins.state.Store(joinsArrive)
	var tun wireConn = discardRunWire{}
	ws := make([][]byte, 8)
	for i := range ws {
		ws[i] = make([]byte, wrapRoom+1200)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := c.sendRun(nil, tun, ws); err != nil {
			b.Fatal(err)
		}
	}
}
