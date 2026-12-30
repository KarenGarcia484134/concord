// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux && !windows && !darwin && !freebsd

package memory

func installed(string) (left func() int64, most int64) { return nil, 0 }

func sockets(string) int64 { return 0 }
