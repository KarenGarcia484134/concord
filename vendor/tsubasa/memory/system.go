// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package memory

// System is how many more bytes the system lets this process have, and how many it may have where it is alone; nil where the
// system does not say the first, and 0 where it says neither.
func System() (left func() int64, most int64) { return installed("") }

// Sockets is how many bytes all TCP connections of this machine may hold together and the system does not think itself short: past
// that it has every one of them take four packets at a time, and it was 2 Mbit/s that a download then had for 900. 0:
// there is no such thing, or nobody knows.
func Sockets() int64 { return sockets("") }
