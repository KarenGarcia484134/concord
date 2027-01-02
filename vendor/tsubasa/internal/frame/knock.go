// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package frame

import "encoding/binary"

// KnockMax is the most knocks one declaration names.
const KnockMax = 8

// Knock is one flow that an end is to open, and the knock the other sends for it: a datagram from the
// other's port Server to this end's address at its port Port, which goes before this end's first datagram
// on that flow. Nonce tells one knock from another of the same ports.
type Knock struct {
	Port, Server, Nonce uint16
}

// AppendKnocks appends ks as FieldKnock and FieldKnocked carry them, KnockMax at the most.
func AppendKnocks(b []byte, ks []Knock) []byte {
	for _, k := range ks[:min(len(ks), KnockMax)] {
		b = binary.BigEndian.AppendUint16(b, k.Port)
		b = binary.BigEndian.AppendUint16(b, k.Server)
		b = binary.BigEndian.AppendUint16(b, k.Nonce)
	}
	return b
}

// ParseKnocks reads what AppendKnocks wrote; a value that is not whole gives the whole ones.
func ParseKnocks(v []byte) []Knock {
	var out []Knock
	for ; len(v) >= 6 && len(out) < KnockMax; v = v[6:] {
		out = append(out, Knock{binary.BigEndian.Uint16(v), binary.BigEndian.Uint16(v[2:]), binary.BigEndian.Uint16(v[4:])})
	}
	return out
}
