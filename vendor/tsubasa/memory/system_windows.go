// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package memory

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func installed(string) (left func() int64, most int64) {
	var is struct { // MEMORYSTATUSEX
		length, load             uint32
		phys, availPhys, page, _ uint64
		_                        [3]uint64
	}
	is.length = uint32(unsafe.Sizeof(is))
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&is))); ok == 0 {
		return nil, 0
	}
	return nil, int64(is.phys)
}

func sockets(string) int64 { return 0 }
