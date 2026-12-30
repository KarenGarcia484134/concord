// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package netcfg

import (
	"time"

	"golang.org/x/sys/windows"

	"github.com/AFK-in-RL/tsubasa/local"
)

// journalDir is where the journals of routes are, and when this system booted.
func journalDir() (dir string, boot int64) {
	return local.StateDir(), time.Now().Add(-windows.DurationSinceBoot()).Unix()
}
