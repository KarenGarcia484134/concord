// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"encoding/binary"
	"unsafe"

	"github.com/AFK-in-RL/tsubasa/netcfg"
	"golang.org/x/sys/unix"
)

// strangerSays is the control message that marks what goes to a stranger (netcfg.StrangerMark).
var strangerSays = marks(netcfg.StrangerMark)

// marks is the control message that marks a datagram.
func marks(mark uint32) []byte {
	b := make([]byte, unix.CmsgSpace(4))
	h := (*unix.Cmsghdr)(unsafe.Pointer(&b[0]))
	h.Level, h.Type = unix.SOL_SOCKET, unix.SO_MARK
	h.SetLen(unix.CmsgLen(4))
	binary.NativeEndian.PutUint32(b[unix.CmsgLen(0):], mark)
	return b
}
