// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

package fec

import (
	"math/bits"
	"sync"
	"unsafe"
)

//go:generate go run gen_lut.go

//go:noescape
func lutPlanes(planes *[8]uint64, coef *byte)

//go:noescape
func lutFill(lut *byte, srcs **byte, at int, next **byte, nextAt int)

//go:noescape
func lutSum(dsts **byte, n int, lut *byte, planes *[8]uint64, at int, keep *byte)

// lutRoom is what sumMany works in.
type lutRoom struct {
	lut     [(12<<5+1<<4)*64 + 63]byte
	planes  [][8]uint64 // of each destination
	row     [64]byte
	src, to []*byte
	idx     []int // which source each of src is
}

var lutPool = sync.Pool{New: func() any { return new(lutRoom) }}

// lutLeast is how many sources are worth a word of 64.
const lutLeast = 48

// lutKeep has the last i bytes of 64 set from its ith on.
var lutKeep = func() (k [128]byte) {
	for i := 64; i < len(k); i++ {
		k[i] = 0xff
	}
	return k
}()

// sumMany is sumBy for many destinations: as many sources as fill words of 64, or nearly, go by the
// LUTs, and the rest as they do into few.
func sumMany(dsts, srcs, coeffs [][]byte, most, l int) {
	n, head := most, 0
	if l > 0 {
		n, head = l, symLenHdr
	}
	room := lutPool.Get().(*lutRoom)
	defer lutPool.Put(room)
	src, idx, to := room.src[:0], room.idx[:0], room.to[:0]
	for i, s := range srcs {
		if l == 0 || len(s) == l {
			src, idx = append(src, unsafe.SliceData(s)), append(idx, i)
		}
	}
	words, left := 0, len(srcs)
	if n >= 64 {
		words = (len(src) + 64 - lutLeast) / 64
	}
	if 64*words < len(src) {
		left = idx[64*words]
	}
	for len(src) < 64*words {
		src = append(src, src[0]) // times nothing
	}
	for _, d := range dsts {
		to = append(to, unsafe.SliceData(d[head:]))
	}
	if len(room.planes) < len(dsts) {
		room.planes = make([][8]uint64, len(dsts))
	}
	lut := &room.lut[-uintptr(unsafe.Pointer(&room.lut))&63]
	for i := 0; i < 64*words; i += 64 {
		of := idx[i:min(i+64, len(idx))]
		for j, row := range coeffs {
			p := &room.planes[j]
			if len(of) == 64 && of[63]-of[0] == 63 {
				lutPlanes(p, &row[of[0]])
			} else {
				clear(room.row[:])
				for x, s := range of {
					room.row[x] = row[s]
				}
				lutPlanes(p, &room.row[0])
			}
			if l > 0 { // as in sumRuns256: the lengths, by the coefficients added up, which is each plane's parity
				c := byte(0)
				for _, w := range p {
					c = c<<1 | byte(bits.OnesCount64(w)&1)
				}
				dsts[j][0] ^= gfMul[c][byte(l>>8)]
				dsts[j][1] ^= gfMul[c][byte(l)]
			}
		}
		for at := 0; at < n; at += 64 {
			from, next, nextAt := min(at, n-64), i, at+64
			if nextAt >= n {
				next, nextAt = (i+64)%(64*words), 0
			}
			lutFill(lut, &src[i], from, &src[next], nextAt)
			lutSum(&to[0], len(to), lut, &room.planes[0], from, &lutKeep[min(n-at, 64)])
		}
	}
	for j := 0; j < len(dsts) && left < len(srcs); j += 4 {
		var rows [4][]byte
		few := dsts[j:min(j+4, len(dsts))]
		for i := range few {
			rows[i] = coeffs[j+i][left:]
		}
		sumBy(few, srcs[left:], rows[:len(few)], most, l)
	}
	clear(src)
	clear(to)
	room.src, room.idx, room.to = src, idx, to
}
