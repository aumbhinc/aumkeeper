package services

import (
	"testing"

	"aumkeeper/internal/domain"
)

// The waste report (#1117) reads the cost at the time from the product
// history line a cost edit writes. This keeps the two in step.
func TestCostEditHistoryLineIsReadableByWasteReport(t *testing.T) {
	for _, tc := range []struct {
		old, new float64
		want     int64
	}{{1, 1.1, 100}, {1234.5, 1300, 123450}, {0, 2.5, 0}} {
		var found bool
		for _, line := range productChanges(domain.Product{Cost: tc.old}, domain.Product{Cost: tc.new}) {
			if got, ok := domain.CostBeforeChange(line); ok {
				found = true
				if got != tc.want {
					t.Errorf("cost %v → %v: read %d cents, want %d", tc.old, tc.new, got, tc.want)
				}
			}
		}
		if !found {
			t.Errorf("cost %v → %v: no history line the waste report can read", tc.old, tc.new)
		}
	}
}
