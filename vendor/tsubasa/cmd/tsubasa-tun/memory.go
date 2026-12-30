// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"log"
	"math"
	"runtime/debug"

	"github.com/AFK-in-RL/tsubasa/memory"
)

// heedMemory has the server keep within the memory that it may have, unless GOMEMLIMIT says how much. Not
// told, the Go runtime lets garbage grow to twice what is in use: a server held to 300 MB was killed with 150 in
// use. Told once, three quarters, it was killed as well: six clients had the kernel hold 110 MB for its sockets. So what is
// left is asked for after each collection, and a third is left in any case, for the kernel may come to take some between two of
// them: twice what is the kernel's to hold (relay.Config), with what it counts beside.
func heedMemory() (kernels int64) {
	left, most := memory.System()
	kernels = min(most/12, memory.Sockets()/2)
	if left != nil && debug.SetMemoryLimit(-1) == math.MaxInt64 {
		memory.Follow(func() int64 { return min(left(), most/3*2+most/8-int64(memory.Held())) }, most/8, most/4)
		memory.From(func() int64 {
			if int64(memory.Held()) < most/4 {
				return most // whoever has taken the rest: a client's data are not refused for that
			}
			return left()
		}, most/16)
		log.Printf("tsubasa-tun server: keeping within %d MB of memory", memory.Limit()>>20)
	}
	return kernels
}
