// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/AFK-in-RL/tsubasa/internal/command"
)

// led is whom this machine's resolver is led to, and what undoes that.
var led struct {
	sync.Mutex
	to   netip.Addr
	undo func()
}

// leadResolver has the resolver that this machine has itself ask server by the adapter tun
// (resolverRules), or everyone where it has none, until undo.
func leadResolver(tun string, server netip.Addr) (undo func(), err error) {
	led.Lock()
	defer led.Unlock()
	users, programs, none := resolversHere()
	who := "this machine's own resolver asks"
	switch {
	case none && len(SystemResolvers(0, "")) == 0:
		return nil, errors.New("this machine asks no resolver by IPv4")
	case none:
		users, who = []string{everyone}, "the programs here, but for root's, ask"
	case len(users) == 0:
		return nil, errors.New("root runs the resolver that this machine has")
	}
	own := slices.DeleteFunc(addrsOf(tun), netip.Addr.Is6)
	if len(own) == 0 {
		return nil, fmt.Errorf("%s has no IPv4 address", tun)
	}
	table := "tsubasa_asks_" + nftName(tun)
	load := func(again bool) error {
		out, err := loadTable("inet "+table, resolverRules(table, tun, own[0], led.to, users, SystemResolvers(0, "")), again)
		if err != nil {
			return fmt.Errorf("nft: %v (%s)", err, bytes.TrimSpace(out))
		}
		return nil
	}
	led.to = server
	if led.undo != nil { // in the place of the one before, with no moment without
		return led.undo, load(false)
	}
	takeOut := kept(func(again bool) func() {
		if again {
			led.Lock()
			defer led.Unlock()
		}
		if e := load(again); e != nil && again {
			log.Printf("netcfg: %v", e)
		} else if e != nil {
			err = e
		}
		return func() { _, _ = command.Run("nft", "delete", "table", "inet", table) }
	})
	if err != nil {
		takeOut()
		return nil, err
	}
	log.Printf("netcfg: what %s others goes to %v by %s: nft table %s (will revert on exit)", who, server, tun, table)
	for _, p := range programs {
		// dnsmasq lets go of what others told it before, at this signal: it would go on giving that
		// for as long as they said.
		if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", p)); string(b) == "dnsmasq\n" {
			_ = syscall.Kill(p, syscall.SIGHUP)
		}
	}
	led.undo = func() {
		led.Lock()
		led.undo = nil
		led.Unlock()
		takeOut()
	}
	return led.undo, nil
}

// resolversHere is the programs that answer at port 53 of this machine, and whom they run as by
// now: dnsmasq opens that port as root, and is so no longer. But for root's: yamabiko is root's too.
// none is that nobody answers there.
func resolversHere() (users []string, programs []int, none bool) {
	var tables []string
	for _, t := range []string{"udp", "udp6"} {
		b, _ := os.ReadFile("/proc/thread-self/net/" + t)
		tables = append(tables, string(b))
	}
	asked := atPort53(tables...)
	if len(asked) == 0 {
		return nil, nil, true
	}
	files, _ := filepath.Glob("/proc/[0-9]*/fd/*")
	for _, f := range files {
		to, _ := os.Readlink(f)
		inode, is := strings.CutPrefix(to, "socket:[")
		p := filepath.Dir(filepath.Dir(f))
		pid, _ := strconv.Atoi(filepath.Base(p))
		if !is || !slices.Contains(asked, strings.TrimSuffix(inode, "]")) || slices.Contains(programs, pid) {
			continue
		}
		status, _ := os.ReadFile(p + "/status")
		_, ids, _ := strings.Cut(string(status), "\nUid:")
		if id := strings.Fields(ids); len(id) > 1 && id[1] != "0" { // the real one, and the one it goes by
			programs = append(programs, pid)
			if !slices.Contains(users, id[1]) {
				users = append(users, id[1])
			}
		}
	}
	return users, programs, false
}
