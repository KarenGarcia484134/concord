// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

package fec

import (
	"bytes"
	"encoding/binary"
	"math"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/cpu"

	"github.com/AFK-in-RL/tsubasa/memory"
)

//go:noescape
func mulAddEOR3(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAddNEON(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulNEON(tab *[32]byte, dst, src *byte, n int)

//go:generate go run gen_sumarm64.go

// sum1 adds the first n bytes, no fewer than 128, of up to 32 sources, each
// times its coefficient, to dst, and sum2, 64 and up, to two destinations at
// once, each with coefficients of its own. They have EOR3 in them, and sum1NEON
// and sum2NEON, which do the same, have not.
//
//go:noescape
func sum1(dst *byte, srcs *[]byte, coefs *byte, k, n int)

//go:noescape
func sum2(dst1, dst2 *byte, srcs *[]byte, coefs1, coefs2 *byte, k, n int)

//go:noescape
func sum1NEON(dst *byte, srcs *[]byte, coefs *byte, k, n int)

//go:noescape
func sum2NEON(dst1, dst2 *byte, srcs *[]byte, coefs1, coefs2 *byte, k, n int)

// Every arm64 processor has NEON. Those with the SHA-3 instructions (Apple's
// since the A13 and M1, Arm's Neoverse V1 and N2 and later) add three values
// in one instruction, EOR3, where the sum of the two halves' products and
// what was there takes NEON two. All add many sources at once, by PMULL, and
// Apple's by AMX where that is faster (amx_arm64.go), on macOS. How much PMULL
// does beside a table differs among those without SHA-3: a Cortex-A53 is
// nearly twice as fast by it, and the manual of the Neoverse N1 has it do half
// of those multiplications at half the rate. So each finds out (init).
var kernels = append(amxKernels(), []kernel{
	{name: "neon-pmull", block: 16, tail: true, usable: cpu.ARM64.HasSHA3, why: "no SHA-3 instructions",
		mulAdd: func(dst, src []byte, c byte) {
			mulAddEOR3(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mul: func(dst, src []byte, c byte) {
			mulNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		group: 4, one: true, few: 5},
	{name: "neon", block: 16, tail: true, usable: true,
		mulAdd: func(dst, src []byte, c byte) {
			mulAddNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mul: func(dst, src []byte, c byte) {
			mulNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		group: 4, one: true},
}...)

func init() {
	if best.few == 0 {
		settle(&best.few, 5, 32, 1)
	}
}

// settle finds *from: how many sources there have to be for the way that they
// are added from there on to be the faster. It costs more to begin and end, and
// less for a source, but how much differs from one processor to the next: so
// repairs are timed both ways, of few sources and of many, and the ways are
// taken to meet where the lines through those times do. Each has some turns,
// since the processor may be slowed for a while, and some goes in a row, since
// one way leaves the sources where the other does not have them near.
func settle(from *int, few, many, repairs int) {
	const size = 1500
	room, src := bytes.Repeat([]byte{1}, many*size), make([][]byte, many) // memory never written to may be one page, over and over
	for i := range src {
		src[i] = room[i*size:][:1400]
	}
	blocks := [2]*Block{NewBlock(src[:few]), NewBlock(src)}
	least := [4]time.Duration{time.Hour, time.Hour, time.Hour, time.Hour}
	for range 3 {
		for i := range least {
			if *from = math.MaxInt; i >= 2 {
				*from = 1
			}
			for range 5 {
				t := time.Now()
				blocks[i%2].Repairs(0, repairs)
				least[i] = min(least[i], time.Since(t))
			}
		}
	}
	*from = meet(few, many, least[0], least[1], least[2], least[3])
	short = sync.OnceValue(memory.Short) // main has not said yet how much there may be
}

// meet is from where on b is less than a, of which each is a line: at few and
// at many it is what is given.
func meet(few, many int, aFew, aMany, bFew, bMany time.Duration) int {
	gain := (aMany - aFew) - (bMany - bFew)
	if gain <= 0 {
		return math.MaxInt
	}
	return max(few, few+1+int((bFew-aFew)*time.Duration(many-few)/gain))
}

// coeffsWide is not called: no kernel here has coeffs.
func coeffsWide(dst []byte, x uint64) { panic("fec: no kernel makes coefficients") }

// sumRoom is the sources that sumRuns adds and their coefficients, where those
// are not all.
type sumRoom struct {
	src  [][]byte
	coef [4][]byte
}

var sumPool = sync.Pool{New: func() any { return new(sumRoom) }}

// sumRuns adds every source into the destinations, no more than four, of whole
// runs of 64 bytes, each times its coefficient in the destination's row: laid
// out where l is 0, else those of length l where they are (sumBy).
func sumRuns(dsts, srcs, coeffs [][]byte, l int) {
	n, at, k := len(dsts[0]), 0, len(srcs)
	if l > 0 {
		n, at, k = l, symLenHdr, 0
		for _, s := range srcs {
			if len(s) == l {
				k++
			}
		}
	}
	if k < len(srcs) {
		room := sumPool.Get().(*sumRoom)
		defer sumPool.Put(room)
		src := room.src[:0]
		for j := range dsts {
			room.coef[j] = room.coef[j][:0]
		}
		for i, s := range srcs {
			if len(s) == l {
				src = append(src, s)
				for j := range dsts {
					room.coef[j] = append(room.coef[j], coeffs[j][i])
				}
			}
		}
		defer clear(src)
		room.src, srcs, coeffs = src, src, room.coef[:]
	}
	if l > 0 { // the first two bytes of each symbol are the same length: one product for all of them
		for j, d := range dsts {
			c := added(coeffs[j][:k])
			d[0] ^= gfMul[c][byte(l>>8)]
			d[1] ^= gfMul[c][byte(l)]
		}
	}
	if best.from > 0 && len(dsts) == 3 && k >= best.from && n >= 64 {
		sumAMX(dsts, srcs, coeffs, at, n)
	} else {
		sumPMULL(dsts, srcs, coeffs, at, n)
	}
}

// sumPMULL adds n bytes of each source, times their coefficients, to the
// destinations from byte at on: 32 sources or fewer at a time, which are near
// yet when the next two destinations take them.
func sumPMULL(dsts, srcs, coeffs [][]byte, at, n int) {
	one, two := sum1, sum2
	if best.name == "neon" {
		one, two = sum1NEON, sum2NEON
	}
	for i, runs := 0, (len(srcs)+31)/32; runs > 0; runs-- {
		k := (len(srcs) - i + runs - 1) / runs
		for d, c := dsts, coeffs; len(d) > 0; {
			r, step := 1, 128
			if len(d) > 1 {
				r, step = 2, 64
			}
			// Few sources, or much done twice at the end, go one by one as fast.
			if whole := (n + step - 1) &^ (step - 1); k < best.few || n < step || 3*whole > 4*n {
				for j := range r {
					for x, s := range srcs[i : i+k] {
						addMul(d[j][at:at+n], s[:n], c[j][i+x])
					}
				}
			} else if r == 2 {
				two(&d[0][at], &d[1][at], &srcs[i], &c[0][i], &c[1][i], k, n)
			} else {
				one(&d[0][at], &srcs[i], &c[0][i], k, n)
			}
			d, c = d[r:], c[r:]
		}
		i += k
	}
}

// added is the sum of all bytes of b.
func added(b []byte) byte {
	x := uint64(0)
	for ; len(b) >= 8; b = b[8:] {
		x ^= binary.NativeEndian.Uint64(b)
	}
	x ^= x >> 32
	x ^= x >> 16
	x ^= x >> 8
	for _, c := range b {
		x ^= uint64(c)
	}
	return byte(x)
}
