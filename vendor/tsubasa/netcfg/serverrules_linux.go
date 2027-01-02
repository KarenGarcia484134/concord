// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"bytes"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"

	"github.com/AFK-in-RL/tsubasa/internal/command"
)

// SetupServer gives the server that listens on ports by UDP, and by TCP, which are the same where
// it does both, its rules, until Undo; with free, the UDP ports that no program has as well, and
// lent are those of them that it may speak first by (serverRules). And the host's firewall lets the UDP ports in (openFor). What cannot be had of
// them the server does without, as it did, and the log says so; where it has no right to change
// the host's there is nothing to say.
func SetupServer(udp, tcp []uint16, free bool, lent []uint16) *ServerRules {
	r := &ServerRules{undo: func() {}}
	ports := append(slices.Clip(udp), tcp...)
	if len(ports) == 0 {
		return r
	}
	name := fmt.Sprintf("tsubasa_%d", ports[0])
	r.undo = kept(func(again bool) (undo func()) {
		_, wan, err := DefaultRoute()
		if err != nil || wan == "" {
			_, wan, _ = defaultRoute6()
		}
		shut := openFor(wan, "", func() {}, letIn(udp)...)
		if leads, sends, ok := setServer(name, udp, tcp, free, lent, again); !ok {
			return shut
		} else if !again {
			r.table, r.free, r.lent = name, leads, sends
		}
		return func() {
			shut()
			_, _ = command.Run("nft", "delete", "table", "inet", name)
		}
	})
	return r
}

// setServer puts the table of a server's rules there, and says whether the free ports are in it, and which of them the
// server can speak first by.
func setServer(name string, udp, tcp []uint16, free bool, lent []uint16, again bool) (leads bool, sends []uint16, ok bool) {
	port := strings.TrimPrefix(name, "tsubasa_")
	if free {
		sends = lent
	}
	out, err := loadTable("inet "+name, serverRules(name, udp, tcp, free, sends), again)
	if err != nil && len(sends) > 0 && !notPermitted(out) {
		sends = nil // this host's nftables may do without that and have all the rest
		out, err = loadTable("inet "+name, serverRules(name, udp, tcp, free, nil), again)
	}
	if err != nil && free && !notPermitted(out) {
		log.Printf("netcfg: the UDP ports that no program has do not lead to %s: this host's nftables is too old for it, or lacks a part: %v %s", port, err, bytes.TrimSpace(out))
		free = false
		out, err = loadTable("inet "+name, serverRules(name, udp, tcp, free, nil), again)
	}
	if err != nil {
		if !notPermitted(out) {
			log.Printf("netcfg: what strangers send to port %s is not held back in the kernel, which takes nftables: %v %s", port, err, bytes.TrimSpace(out))
		}
		return false, nil, false
	}
	if !again {
		also := ""
		if free {
			also = ", and every UDP port that no program has leads there"
		}
		log.Printf("netcfg: strangers' packets to port %s are let in at %d a second from each%s: nft table %s (-firewall=false leaves the host's rules alone)", port, strangerRate, also, name)
	}
	return free, sends, true
}

func notPermitted(out []byte) bool { return bytes.Contains(out, []byte("not permitted")) }

// ByFreePort is a test of whether the flow from an address came to a port that no program
// has, nil where those do not lead to the server.
func (r *ServerRules) ByFreePort() func(from netip.AddrPort) bool {
	if !r.free {
		return nil
	}
	return func(from netip.AddrPort) bool {
		came := "came4"
		if from.Addr().Is6() {
			came = "came6"
		}
		_, err := command.Run("nft", "get", "element", "inet", r.table, came, fmt.Sprintf("{ %v . %d }", from.Addr(), from.Port()))
		return err == nil
	}
}

// Undo takes the rules out.
func (r *ServerRules) Undo() { r.undo() }
