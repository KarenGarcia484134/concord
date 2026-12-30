// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
)

const (
	leadPref  = "5302" // behind the two of answers (backWays)
	leadTable = "7963"
)

// LeadIn has all that these devices behind this machine send come into the tunnel, also what is for a network that has a
// route outside; what is for a private one goes as before, and so does all that others send. undo takes it out.
func LeadIn(tunName string, devices []netip.Prefix) (undo func(), err error) {
	undo = func() {
		for IPRun("rule", "del", "pref", leadPref) == nil {
		}
		_ = IPRun("route", "flush", "table", leadTable)
	}
	undo() // a run that was killed may have left some
	if len(devices) == 0 {
		return undo, nil
	}
	ways := [][]string{{"default", "dev", tunName}}
	for _, private := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "224.0.0.0/3"} {
		ways = append(ways, []string{"throw", private}) // the next table is asked
	}
	for _, way := range ways {
		err = errors.Join(err, IPRun(append(append([]string{"route", "replace"}, way...), "table", leadTable)...))
	}
	// Who is answered from such a network is answered by the tunnel's interface, and the way there is another.
	_ = os.WriteFile("/proc/sys/net/ipv4/conf/"+tunName+"/rp_filter", []byte("2"), 0o644)
	here := netsHere()
	for _, d := range devices {
		by := slices.IndexFunc(here, func(n netHere) bool { return n.on.Contains(d.Addr()) })
		if by < 0 {
			err = errors.Join(err, fmt.Errorf("netcfg: this machine is on no network that %v is of", d))
			continue
		}
		// By that interface alone: what this machine sends itself, from an address there, is none of a device's.
		err = errors.Join(err, IPRun("rule", "add", "pref", leadPref, "from", d.String(), "iif", here[by].iface, "lookup", leadTable))
	}
	return undo, err
}
