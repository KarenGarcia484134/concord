// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package netcfg

// AnswerBack is for Linux. Windows answers by the interface whose address was spoken to; macOS and
// FreeBSD by their routes, as Linux without this.
func (r *Routes) AnswerBack() {}
