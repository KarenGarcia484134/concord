// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package netcfg

// ForgetNames is for Windows, which keeps the answer that there is no such name.
func ForgetNames() {}
