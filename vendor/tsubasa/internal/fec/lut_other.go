// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !amd64 || purego

package fec

// sumMany is not called: no kernel here has many.
func sumMany(dsts, srcs, coeffs [][]byte, n, l int) { panic("fec: no kernel adds into many") }
