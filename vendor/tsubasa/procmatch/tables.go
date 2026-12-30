// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows || linux

package procmatch

import "slices"

// Listening is what takes in TCP connections on this machine, and whose each is.
func Listening() ([]Flow, error) {
	t, err := New().Read()
	return slices.DeleteFunc(t.All(), func(f Flow) bool { return !f.Listening }), err
}
