// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux && !windows

package relay

import "net"

// batchWriter is Linux's and Windows's; elsewhere there is none and datagrams go
// one at a time.
type batchWriter struct{}

const joinsUnasked = true

func newBatchWriter(packetWire, *joins) *batchWriter { return nil }

func (b *batchWriter) write([][]byte, []*net.UDPAddr, bool) error { return nil }

func (b *batchWriter) takeRefusal() error { return nil }
func (b *batchWriter) takeLong() int      { return 0 }

func eopOf(_ [][]byte, _ []*net.UDPAddr, i int) int { return i + 1 }
