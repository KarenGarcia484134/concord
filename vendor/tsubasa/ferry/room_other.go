// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package ferry

import (
	"net"
	"syscall"
)

func forceRoom(syscall.Conn, int) bool { return false }

func hold(*net.TCPConn, int) {} // nor is it counted to the program there

func holds(*net.TCPConn) int64 { return 0 }
