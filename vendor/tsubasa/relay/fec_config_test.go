// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"testing"
)

// Concord: sparse lossless traffic keeps the configured repair floor.
func TestLosslessThinFECUsesMinimumRedundancy(t *testing.T) {
	cfg := FECConfig{MaxGen: 16, MinRedundancy: 1}
	if got := cfg.redundancyFor(0, 5, 4, 1); got != 1 {
		t.Fatalf("five lossless symbols: %d repairs, want 1", got)
	}
	if got := cfg.redundancyFor(0.2, 5, 4, 1); got <= 1 {
		t.Fatalf("lossy sample used only %d repairs", got)
	}
}
