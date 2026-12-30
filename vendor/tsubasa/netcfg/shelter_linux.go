// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"bytes"
	"log"
	"net/netip"
	"os/exec"
	"slices"

	"github.com/AFK-in-RL/tsubasa/internal/command"
)

// Shelter has what is for this machine's addresses in the tunnel come by the tunnel's interface alone,
// until undo (shelterRules).
func Shelter(tun string, own ...netip.Addr) (undo func()) {
	own = slices.DeleteFunc(slices.Clone(own), func(a netip.Addr) bool { return !a.IsValid() })
	if len(own) == 0 || validateInterfaceName(tun) != nil {
		return func() {}
	}
	name := "tsubasa_shelter_" + nftName(tun)
	return kept(func(again bool) (undo func()) {
		var out []byte
		_, err := exec.LookPath("nft")
		if err == nil {
			if out, err = loadTable("inet "+name, shelterRules(name, tun, own), again); err == nil {
				return func() { _, _ = command.Run("nft", "delete", "table", "inet", name) }
			}
		}
		var undos []func()
		undo = func() {
			for _, undo := range undos {
				undo()
			}
		}
		for _, a := range own {
			takeOut, ierr := keepIptables(iptablesOf(a), shelterRule(tun, a))
			if undos = append(undos, takeOut); ierr != nil {
				undo()
				if !again {
					log.Printf("netcfg: who is on this machine's own network can speak to its address in the tunnel, %v: neither nft (%v %s) nor %s (%v) keeps that from it", a, err, bytes.TrimSpace(out), iptablesOf(a), ierr)
				}
				return func() {}
			}
		}
		return undo
	})
}

func iptablesOf(a netip.Addr) string {
	if a.Is6() {
		return "ip6tables"
	}
	return "iptables"
}
