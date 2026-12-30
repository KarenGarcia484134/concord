// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"

	"github.com/AFK-in-RL/tsubasa/internal/command"
)

// systemPorts is where this system has the ports of its own programs' flows.
func systemPorts() (first, last int) {
	first, last = 32768, 60999
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		var a, z int
		if n, _ := fmt.Sscan(string(b), &a, &z); n == 2 && 0 < a && a < z && z <= 65535 {
			first, last = a, z
		}
	}
	return first, last
}

// lend has no client of nets go out by a port that is the host's (lendRules), until undo, and says
// whether it could: else the ports of own at least are to be kept from them by whoever does the NAT
// (gatewayMasquerade).
func lend(nets []backNet, own []uint16, again bool) (undo func(), ok bool) {
	undo = func() {}
	if _, err := exec.LookPath("nft"); err != nil {
		return undo, false
	}
	name := strings.Replace(gatewayNftTable(nets[0].subnet), gatewayNftPrefix, "tsubasa_lent", 1)
	first, last := systemPorts()
	first, last = lentPorts(first, last, own)
	if out, err := loadTable("inet "+name, lendRules(name, nets, own, first, last), again); err != nil {
		if !again && !notPermitted(out) {
			log.Printf("netcfg: a client may go out by the port of a program of this host, other than this one: the host's nftables is too old to tell, or lacks a part: %v %s", err, bytes.TrimSpace(out))
		}
		return undo, false
	}
	return func() { _, _ = command.Run("nft", "delete", "table", "inet", name) }, true
}
