// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"math"
	"reflect"
	"testing"
	"time"
)

// Concord: a rate dip while loss is still warm does not favor an idle path.
func TestPeakRateRetainsLoadAcrossAPause(t *testing.T) {
	now := time.Now()
	ps := &pathSet{load: 0.55, loadRate: 1000, rate: 1000, peakRate: 1000, rateAt: now}
	for i := 1; i <= 5; i++ {
		ps.updateRate(now.Add(time.Duration(i)*evalEvery), 0)
	}
	paths := []candidate{
		{id: 0, loss: 0.45, n: 4000, known: true, judged: true},
		{id: 1, n: 600, known: true, judged: true},
	}
	got := choose(paths, []uint8{0}, 1, ps.loadNow())
	if !reflect.DeepEqual(got, []uint8{0}) {
		t.Fatalf("active paths = %v after rate fell to %.0f; load = %.2f", got, ps.rate, ps.loadNow())
	}
}

func TestHeavyLossSettlesTrialEarlyAndStartsCooldown(t *testing.T) {
	now := time.Now()
	ps := &pathSet{load: 0.30, rate: 1000}
	s := &pathSend{onTrust: true, promised: 0, replacedLoss: 0.45}
	ps.finishTrial(s, now, 0.6, joinSamples-1)
	if !s.onTrust {
		t.Fatal("trial ended before the minimum sample")
	}
	ps.finishTrial(s, now, 0.6, joinSamples)
	if s.onTrust || ps.load != 0.6 || ps.switchAfter != now.Add(15*time.Second) {
		t.Fatalf("trial %v, load %.2f, cooldown %v", s.onTrust, ps.load, ps.switchAfter.Sub(now))
	}
	s2 := &pathSend{onTrust: true, promised: 0, replacedLoss: 0.6}
	ps.finishTrial(s2, now.Add(20*time.Second), 0.1, ps.judge())
	if s2.onTrust || math.Abs(ps.load-0.1) > 1e-9 {
		t.Fatalf("full clean trial should lower load: trial %v, load %.2f", s2.onTrust, ps.load)
	}
}
