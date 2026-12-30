// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (ppc64 || ppc64le) && vsx && !purego

package fec

import (
	"encoding/binary"
	"sync"
	"unsafe"

	"golang.org/x/sys/cpu"
)

//go:noescape
func mulAddVSX(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulVSX(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func sum1VSX(to *[4]*byte, at, flits int, from *source, k int)

//go:noescape
func sum2VSX(to *[4]*byte, at, flits int, from *source, k int)

//go:noescape
func sum4VSX(to *[4]*byte, at, flits int, from *source, k int)

//go:noescape
func sum1P10(to *[4]*byte, at, flits int, from *source, k int)

//go:noescape
func sum2P10(to *[4]*byte, at, flits int, from *source, k int)

//go:noescape
func sum4P10(to *[4]*byte, at, flits int, from *source, k int)

type source struct {
	at   *byte
	tabs [4]*table
	far  uintptr // dcbt
}

const flit, ahead = 128, 32

type table struct {
	nibbles [32]byte // hi lo, le: backwards
	rows    [4]uint32
}

var products = func() *[256]table {
	t, turn := new([256]table), 16
	if binary.NativeEndian.Uint16([]byte{1, 0}) == 1 {
		turn = 15
	}
	for c := range t {
		for i, b := range nibbles[c] {
			t[c].nibbles[i^turn] = b
		}
		for b := range 4 {
			for x, q := uint32(gmul(byte(c), 1<<(2*b))), 0; q < 4; x, q = x>>2, q+1 {
				t[c].rows[q] |= (x&1 | x&2<<6) << (8 * b)
			}
		}
	}
	return t
}()

func mulAddPOWER(dst, src []byte, c byte) {
	mulAddVSX(&products[c].nibbles, unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
}

func mulPOWER(dst, src []byte, c byte) {
	mulVSX(&products[c].nibbles, unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
}

var kernels = []kernel{
	{name: "power10", block: 16, tail: true, usable: cpu.PPC64.IsPOWER10, why: "no ISA 3.1",
		mulAdd: mulAddPOWER, mul: mulPOWER, group: 4, one: true},
	{name: "power8", block: 16, tail: true, usable: true,
		mulAdd: mulAddPOWER, mul: mulPOWER, group: 4, one: true},
	// slow. because it is there
	{name: "mma", block: 16, tail: true, usable: hasMMA(), why: "no matrix unit",
		mulAdd: mulAddPOWER, mul: mulPOWER, group: 4, one: true},
}

// unused
func coeffsWide(dst []byte, x uint64) { panic("fec: no kernel makes coefficients") }

var sumPool = sync.Pool{New: func() any { return new([]source) }}

// see amd64
func sumRuns(dsts, srcs, coeffs [][]byte, l int) {
	n, at := len(dsts[0]), 0
	if l > 0 {
		n, at = l, symLenHdr
	}
	room := sumPool.Get().(*[]source)
	defer sumPool.Put(room)
	from := (*room)[:0]
	var all [4]byte
	for i, s := range srcs {
		if l > 0 && len(s) != l {
			continue
		}
		f := source{at: unsafe.SliceData(s)}
		for j, d := range dsts {
			c := coeffs[j][i]
			all[j] ^= c
			if f.tabs[j] = &products[c]; n < flit {
				addMul(d[at:at+n], s[:n], c)
			}
		}
		from = append(from, f)
	}
	for j, d := range dsts {
		if l > 0 {
			d[0] ^= gfMul[all[j]][byte(l>>8)]
			d[1] ^= gfMul[all[j]][byte(l)]
		}
	}
	if len(from) > 0 && n >= flit {
		if len(from)%2 == 1 && best.name != "power8" { // p10 wants pairs
			none := &products[0]
			from = append(from, source{at: from[0].at, tabs: [4]*table{none, none, none, none}})
		}
		for i := range from {
			j := i + ahead
			from[i].far = uintptr(unsafe.Pointer(from[j%len(from)].at)) + flit - 1
			if j >= len(from) {
				from[i].far += flit // wrapped
			}
		}
		// tail: last flit again, on a copy
		var to, tail [4]*byte
		var last [4][flit]byte
		for j, d := range dsts {
			copy(last[j][:], d[at+n-flit:])
			to[j], tail[j] = &d[at], &last[j][0]
		}
		sum(len(dsts), &to, 0, n/flit, from)
		if n%flit > 0 {
			sum(len(dsts), &tail, n-flit, 1, from)
			for j, d := range dsts {
				copy(d[at+n-flit:], last[j][:])
			}
		}
	}
	clear(from)
	*room = from
}

func sum(dsts int, to *[4]*byte, at, flits int, from []source) {
	f, k := unsafe.SliceData(from), len(from)
	switch ten := best.name != "power8"; {
	case best.name == "mma" && dsts == 4:
		sumMMA(to, at, flits, f, k)
	case ten && dsts == 4:
		sum4P10(to, at, flits, f, k)
	case ten && dsts == 2:
		sum2P10(to, at, flits, f, k)
	case ten:
		sum1P10(to, at, flits, f, k)
	case dsts == 4:
		sum4VSX(to, at, flits, f, k)
	case dsts == 2:
		sum2VSX(to, at, flits, f, k)
	default:
		sum1VSX(to, at, flits, f, k)
	}
}
