// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package netcfg

// Another system than Windows asks one resolver for a name, or knows by itself which.

func AsksOnlyHere(string) error { return nil }

func Networks() []Network { return nil }
