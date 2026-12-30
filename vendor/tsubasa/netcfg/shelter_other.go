// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package netcfg

import "net/netip"

// Shelter is for Linux. Windows takes a packet for an address by that address's interface alone;
// macOS and FreeBSD take it by any, and nothing here keeps that from them.
func Shelter(string, ...netip.Addr) (undo func()) { return func() {} }
