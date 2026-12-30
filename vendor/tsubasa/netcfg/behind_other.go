// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package netcfg

import "net/netip"

// Behind is Linux's: no other system has yamabiko for a gateway.
func Behind(_ bool, src, _ netip.AddrPort) netip.Addr { return src.Addr() }
