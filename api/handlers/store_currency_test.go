package handlers

import (
	"strings"
	"testing"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/repository"
)

// #1335: stock history notes are parsed in every currency. Staff who may not
// see cost must not see it in rupees either, and change given still counts.
func TestCurrencyNotesAreReadBack(t *testing.T) {
	for note, want := range map[string]string{
		"Ref A1 · $26.88 per Case · dented":         "Ref A1 · dented",
		"Ref A1 · Rs 1,23,456.00 per Case · dented": "Ref A1 · dented",
		"Ref A1 · Rs 26.88 per unit":                "Ref A1",
		"Ref A1 · Rs 2…":                            "Ref A1",
	} {
		if got := noteWithoutCost(note); got != want {
			t.Errorf("noteWithoutCost(%q) = %q, want %q", note, got, want)
		}
	}
	for note, want := range map[string]float64{
		"Cash handed over $40.00, change $7.32":                  7.32,
		"Cash handed over Rs 2,000.00, change Rs 1,234.50":       1234.5,
		"Cash handed over Rs 2,00,000.00, change Rs 1,23,456.00": 123456,
		"exchange rate 5": 0,
	} {
		if got := changeFromNote(note); got != want {
			t.Errorf("changeFromNote(%q) = %v, want %v", note, got, want)
		}
	}
}

// The pickup order check writes the order total in the business's currency.
func TestPickupDiscrepancyUsesTheBusinessCurrency(t *testing.T) {
	d := repository.PickupDiscrepancy{Kind: repository.DiscrepancyNoPaymentRecord, Amount: 1234.5}
	for code, want := range map[string]string{"USD": "(order total $1,234.50)", "NPR": "(order total Rs 1,234.50)"} {
		if problem, _ := describePickupDiscrepancy(d, currency.For(code)); !strings.Contains(problem, want) {
			t.Errorf("%s: %q missing %q", code, problem, want)
		}
	}
}
