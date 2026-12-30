// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (!darwin || ios) && !purego

package fec

func amxKernels() []kernel { return nil }

// sumAMX is not called: no kernel here has from.
func sumAMX(dsts, srcs, coeffs [][]byte, at, n int) { panic("fec: no AMX") }
