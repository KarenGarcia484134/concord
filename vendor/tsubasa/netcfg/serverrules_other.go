// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package netcfg

import "net/netip"

// SetupServer is Linux's.
func SetupServer(_, _ []uint16, _ bool, _ []uint16) *ServerRules { return &ServerRules{} }

func (*ServerRules) Undo() {}

func (*ServerRules) ByFreePort() func(netip.AddrPort) bool { return nil }
