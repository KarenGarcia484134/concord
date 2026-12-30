// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package faketcp

import (
	"encoding/binary"
	"net/netip"

	"golang.org/x/net/bpf"
)

// flowFilter is what the monitor is shown: the frames that have a segment from peer to port, whose IP
// header is behind the first ahead bytes.
func flowFilter(ahead int, peer netip.AddrPort, port uint16) ([]bpf.RawInstruction, error) {
	ip := uint32(ahead)
	src, proto, version := ip+12, ip+9, uint32(4)
	if peer.Addr().Is6() {
		src, proto, version = ip+8, ip+6, 6
	}
	var prog []bpf.Instruction
	is := func(v uint32, load ...bpf.Instruction) { // or it goes to the end, where it is refused
		prog = append(append(prog, load...), bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: v})
	}
	is(version, bpf.LoadAbsolute{Off: ip, Size: 1}, bpf.ALUOpConstant{Op: bpf.ALUOpShiftRight, Val: 4})
	is(6, bpf.LoadAbsolute{Off: proto, Size: 1})
	for a := peer.Addr().AsSlice(); len(a) > 0; a = a[4:] {
		is(binary.BigEndian.Uint32(a), bpf.LoadAbsolute{Off: src, Size: 4})
		src += 4
	}
	long := bpf.Instruction(bpf.LoadMemShift{Off: ip}) // how long the IP header is
	if version == 6 {
		long = bpf.LoadConstant{Dst: bpf.RegX, Val: ipv6HdrLen}
	}
	is(uint32(peer.Port())<<16|uint32(port), long, bpf.LoadIndirect{Off: ip, Size: 4})
	prog = append(prog, bpf.RetConstant{Val: 1<<32 - 1}, bpf.RetConstant{})
	for i, p := range prog {
		if j, ok := p.(bpf.JumpIf); ok {
			j.SkipTrue = uint8(len(prog) - 2 - i)
			prog[i] = j
		}
	}
	return bpf.Assemble(prog)
}
