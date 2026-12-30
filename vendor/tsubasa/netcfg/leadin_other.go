// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package netcfg

import "net/netip"

// LeadIn is for Linux, where there may be devices behind this machine.
func LeadIn(string, []netip.Prefix) (undo func(), err error) { return func() {}, nil }
