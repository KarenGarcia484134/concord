// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os/exec"
	"syscall"

	"github.com/AFK-in-RL/tsubasa/internal/command"
	"golang.org/x/sys/unix"
)

// answers are the routes of what is answered to somebody outside (backRules), for one family.
type answers struct {
	tun  string
	v6   bool
	wan  string // whose the rules are
	undo func()
}

// AnswerBack has whoever comes to this machine from outside answered by the way they came.
func (r *Routes) AnswerBack() {
	if _, err := exec.LookPath("nft"); err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for v6 := range r.sets {
		a := &answers{tun: r.t.name, v6: v6 == 1, undo: func() {}}
		a.clear()
		r.sets[v6] = append(r.sets[v6], a)
		if _, err := a.lay(r.out[v6]); err != nil {
			log.Print(err)
		}
	}
}

func (a *answers) ip(args ...string) error {
	if a.v6 {
		args = append([]string{"-6"}, args...)
	}
	return IPRun(args...)
}

func (a *answers) lay(out routeSpec) ([]routeSpec, error) {
	if out.iface == "" {
		return nil, nil // look comes again when there is one
	}
	way := []string{"route", "replace", "default", "dev", out.iface, "table", backTable}
	if out.gateway != "" {
		way = append(way, "via", out.gateway)
	}
	if err := a.ip(way...); err != nil {
		return nil, fmt.Errorf("netcfg: who comes from outside is answered by the tunnel: %w", err)
	}
	_ = a.ip("route", "replace", "unreachable", "default", "metric", "9999", "table", backTable) // while that is gone, by which it is seen
	if out.iface == a.wan {
		return nil, nil
	}
	a.undo()
	fam, table := map[bool]string{false: "ip", true: "ip6"}[a.v6], "tsubasa_back_"+nftName(a.tun)
	var err error
	undo := kept(func(again bool) func() {
		if said, e := loadTable(fam+" "+table, backRules(fam, table, out.iface), again); e != nil {
			err = fmt.Errorf("netcfg: who comes from outside is answered by the tunnel: nft: %v (%s)", e, bytes.TrimSpace(said))
		}
		return func() { _, _ = command.Run("nft", "delete", "table", fam, table) }
	})
	a.wan, a.undo = out.iface, undo
	for _, w := range backWays(a.v6) {
		if e := a.ip(append([]string{"rule", "add"}, w...)...); e != nil && err == nil {
			err = e
		}
	}
	if err != nil {
		a.Close()
	}
	return nil, err
}

// clear takes the rules of routing out, those that a run that was killed has left among them.
func (a *answers) clear() {
	for _, w := range backWays(a.v6) {
		for a.ip(append([]string{"rule", "del"}, w...)...) == nil {
		}
	}
}

func (a *answers) Close() {
	a.undo()
	a.wan, a.undo = "", func() {}
	a.clear()
	_ = a.ip("route", "flush", "table", backTable)
}

// gone is whether the way out is there no longer: it goes with its interface, which may come back
// under the same name.
func (a *answers) gone() bool {
	to := "240.0.0.1:9" // nobody's
	if a.v6 {
		to = "[3fff::1]:9"
	}
	marked := net.Dialer{Control: func(_, _ string, c syscall.RawConn) (err error) {
		_ = c.Control(func(fd uintptr) { err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, backMark) })
		return err
	}}
	c, err := marked.Dial("udp", to) // nothing is sent
	if err == nil {
		_ = c.Close()
	}
	return a.wan != "" && err != nil
}
