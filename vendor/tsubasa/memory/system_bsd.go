// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build darwin || freebsd

package memory

import "golang.org/x/sys/unix"

func installed(string) (left func() int64, most int64) {
	for _, name := range []string{"hw.memsize", "hw.physmem"} { // macOS, FreeBSD
		if n, err := unix.SysctlUint64(name); err == nil {
			return nil, int64(n)
		}
	}
	return nil, 0
}

func sockets(string) int64 { return 0 }
