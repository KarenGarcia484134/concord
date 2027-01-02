// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"testing"
	"time"
)

func TestCRReportIgnoresReorderedAck(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	e := NewAt(t0)
	e.Seed(60 * time.Millisecond)
	e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
	e.Offer(1<<20, t0)

	// Packet 1 encounters a 70ms forward delay (arrives at RecvAt=100ms);
	// packets 2 and 3 traverse a clean 30ms one-way path (RecvAt=130ms, 170ms).
	e.OnSend(1, 1200, t0, Offered, true)
	e.OnSend(2, 1200, t0.Add(100*time.Millisecond), Offered, true)
	e.OnSend(3, 1200, t0.Add(140*time.Millisecond), Offered, true)

	// Newer report R2 arrives first on time.
	e.OnAck(Ack{Ctr: 2, Number: 2, Packets: 2, Bytes: 2400, RecvAt: 130 * time.Millisecond}, t0.Add(160*time.Millisecond))
	if got := e.rate.cr.maxRTT; got != 60*time.Millisecond {
		t.Fatalf("initial cr.maxRTT = %v, want 60ms", got)
	}

	// Older report R1 (strictly smaller Ctr, Number, Packets, Bytes, RecvAt) arrives overtaken.
	e.OnAck(Ack{Ctr: 1, Number: 1, Packets: 1, Bytes: 1200, RecvAt: 100 * time.Millisecond}, t0.Add(170*time.Millisecond))
	if e.rate.cr.maxRTT != 60*time.Millisecond || e.rate.crQueued() {
		t.Errorf("reordered ack polluted Careful Resume: cr.maxRTT=%v queued=%v", e.rate.cr.maxRTT, e.rate.crQueued())
	}

	// Subsequent clean in-order report R3 must not falsely retreat from R1's stale queue spike.
	e.OnAck(Ack{Ctr: 3, Number: 3, Packets: 3, Bytes: 3600, RecvAt: 170 * time.Millisecond}, t0.Add(200*time.Millisecond))
	if v := e.View(); v.Filled || v.Resume != "jumped" {
		t.Fatalf("subsequent clean ack falsely retreated: filled=%v resume=%q", v.Filled, v.Resume)
	}
}

func TestCRReportDuplicateAndQueuedRetreat(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	e := NewAt(t0)
	e.Seed(60 * time.Millisecond)
	e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
	e.Offer(1<<20, t0)

	e.OnSend(1, 1200, t0, Offered, true)
	e.OnSend(2, 1200, t0.Add(20*time.Millisecond), Offered, true)

	// Anchor report for packet 1.
	e.OnAck(Ack{Ctr: 1, Number: 1, Packets: 1, Bytes: 1200, RecvAt: 30 * time.Millisecond}, t0.Add(60*time.Millisecond))

	// Retransmitted identical report (ReportNow again=true, higher Hold) is ignored via si.told.
	e.OnAck(Ack{Ctr: 1, Number: 1, Packets: 1, Bytes: 1200, RecvAt: 30 * time.Millisecond, Hold: 30 * time.Millisecond}, t0.Add(90*time.Millisecond))
	if v := e.View(); v.Filled || v.Resume != "jumped" {
		t.Fatalf("duplicate report changed state: filled=%v resume=%q", v.Filled, v.Resume)
	}

	// Genuine in-order report with queue growth (owd 100ms vs min 30ms -> rs.out=130ms) and low delivery rate retreats.
	e.OnAck(Ack{Ctr: 2, Number: 2, Packets: 2, Bytes: 2400, RecvAt: 120 * time.Millisecond}, t0.Add(150*time.Millisecond))
	if v := e.View(); !v.Filled || v.Resume != "retreated" {
		t.Fatalf("queued in-order report did not retreat: filled=%v resume=%q", v.Filled, v.Resume)
	}
}
