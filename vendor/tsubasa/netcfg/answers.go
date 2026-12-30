// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"fmt"
	"strings"
)

// Somebody outside begins something with this machine, or with one behind it whose port a router
// lets in, and is answered: by the tunnel, as everything goes, and so from an address that the exit's
// network does not let out. backRules is the nft table, of the family fam, that knows what has been begun by the
// interface that this machine goes out by, and marks its answers. Such go by a table of routes with the way out
// alone (backTable), once the networks that this machine is on have been looked for.
func backRules(fam, table, wan string) string {
	return strings.NewReplacer("FAM", fam, "TABLE", table, "WAN", wan, "MARK", fmt.Sprintf("%#x", backMark)).Replace(`table FAM TABLE
delete table FAM TABLE
table FAM TABLE {
	chain came {
		type filter hook prerouting priority -140; policy accept;
		iifname "WAN" ct direction original ct mark set ct mark | MARK
		iifname != "WAN" ct mark & MARK != 0 meta mark set meta mark | MARK
	}
	chain answers {
		type route hook output priority -140; policy accept;
		ct mark & MARK != 0 meta mark set meta mark | MARK
	}
}
`)
}

const (
	backMark  = 1 << 30 // one bit: others have theirs beside it
	backTable = "7962"
)

// backWays are the rules of routing for what has the mark: the main table but for its routes that
// are no longer than halves, the tunnel's halves and what IPv6 is led into it by, and then backTable.
func backWays(v6 bool) [][]string {
	halves := "1"
	if v6 {
		halves = "3"
	}
	mark := fmt.Sprintf("%#x/%#x", backMark, backMark)
	return [][]string{
		{"pref", "5300", "fwmark", mark, "lookup", "main", "suppress_prefixlength", halves},
		{"pref", "5301", "fwmark", mark, "lookup", backTable},
	}
}
