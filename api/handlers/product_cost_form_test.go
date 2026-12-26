package handlers

import (
	"testing"

	"aumkeeper/internal/domain"
)

// The edit form writes an averaged cost to the cent. What it writes must
// read back as the same cents, or saving any other detail looks like a
// change of cost (#578): $1.1250 used to show 1.12 but count as 113 cents.
func TestAveragedCostRoundTripsThroughEditForm(t *testing.T) {
	for _, cost := range []float64{1.125, 0.125, 2.675, 1.005, 3.3333, 4.0050, 0.0049, 12.5} {
		shown := productForm(domain.Product{Cost: cost}).Cost
		back, ok := amount(shown)
		if !ok || domain.Cents(back) != domain.Cents(cost) {
			t.Errorf("cost %v shows as %q, which reads back as %d cents, want %d", cost, shown, domain.Cents(back), domain.Cents(cost))
		}
	}
}
