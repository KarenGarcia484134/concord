// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (ppc64 || ppc64le) && vsx && !purego

package fec

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

//go:noescape
func sum4MMA(to *[4]*byte, at, beats int, from *rows, k int)

type rows struct {
	at *byte
	x  [4][2]uint64
}

var rowsPool = sync.Pool{New: func() any { return new([]rows) }}

func sumMMA(to *[4]*byte, at, flits int, from *source, k int) {
	room := rowsPool.Get().(*[]rows)
	defer rowsPool.Put(room)
	m := (*room)[:0]
	for _, f := range unsafe.Slice(from, k) {
		r := rows{at: f.at}
		for q := range r.x {
			for j, t := range f.tabs {
				r.x[q][j/2] = r.x[q][j/2]<<32 | uint64(t.rows[q])
			}
		}
		m = append(m, r)
	}
	sum4MMA(to, at, flits*flit/8, &m[0], k)
	clear(m)
	*room = m
}

// x/sys has no flag for it
func hasMMA() bool {
	const hwcap2, mma = 26, 0x20000
	aux, _ := unix.Auxv()
	for _, v := range aux {
		if v[0] == hwcap2 {
			return v[1]&mma != 0
		}
	}
	return false
}
