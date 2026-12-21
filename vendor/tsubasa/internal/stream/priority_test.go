// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import "testing"

// Concord: a new request and a short response go ahead of queued bulk data.
func TestShortStreamsPrecedeBulk(t *testing.T) {
	c := &Conn{
		cfg:         Config{Client: true, StreamWindow: 1 << 20, ConnWindow: 1 << 20, MaxStreams: 8},
		streams:     make(map[uint64]*Stream),
		connPeerMax: 1 << 20,
		peerWindow:  1 << 20,
		nextID:      1,
	}
	bulk, _ := c.Open("bulk.test:1")
	bulk.openSent, bulk.sendNext, bulk.peerMax = true, shortStreamBytes, 1<<20
	bulk.sendQ.push(make([]byte, 64<<10))
	request, _ := c.Open("short.test:1")
	request.sendQ.push([]byte("get"))
	response := c.peerStream(2)
	response.sendQ.push([]byte("ok"))
	_, sent := c.fill(nil, 1300, nil)
	if len(sent) < 4 || sent[0].typ != fOpen || sent[0].id != request.id ||
		sent[1].id != request.id || sent[1].len != 3 || sent[2].id != response.id ||
		sent[2].len != 2 || sent[3].id != bulk.id {
		t.Fatalf("packet did not deliver both short streams before bulk: %+v", sent)
	}
}
