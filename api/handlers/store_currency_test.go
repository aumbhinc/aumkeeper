package handlers

import (
	"strings"
	"testing"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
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

// A sale sent again with a difference is told what is recorded in the
// business's currency, paid or not (#1627 review).
func TestReceiptWarningUsesTheBusinessCurrency(t *testing.T) {
	paid := domain.Order{Status: domain.OrderStatusFulfilled, Total: 123456, SalePosted: true,
		Items: []domain.OrderItem{{Quantity: 1}}, Payments: []domain.InvoicePayment{{Method: "cash", Amount: 123456}}}
	unpaid := domain.Order{Status: domain.OrderStatusOpen, Total: 1234.5, Items: []domain.OrderItem{{Quantity: 1}}}
	for code, want := range map[string][2]string{
		"USD": {"Recorded as Cash, $123,456.00.", "$0.00 of $1,234.50 is recorded as paid."},
		"NPR": {"Recorded as Cash, Rs 1,23,456.00.", "Rs 0.00 of Rs 1,234.50 is recorded as paid."},
	} {
		for i, o := range []domain.Order{paid, unpaid} {
			w := receiptWarning(o, sentMore, receiptViewer{Manager: true}, currency.For(code))
			if w == nil {
				t.Fatalf("%s: no warning", code)
			}
			if text := strings.Join(w.Text, " "); !strings.Contains(text, want[i]) || code != "USD" && strings.Contains(text, "$") {
				t.Errorf("%s: %q, want %q and no other currency", code, text, want[i])
			}
		}
	}
}

// A free pickup whose invoice was voided before the handoff can't be fixed
// by creating one, so the check says to ask the bookkeeper (#1772 review).
func TestFreePickupDiscrepancyAdvice(t *testing.T) {
	d := repository.PickupDiscrepancy{Kind: repository.DiscrepancyFreeNotInvoiced}
	if _, next := describePickupDiscrepancy(d, currency.For("USD")); !strings.Contains(next, "create its invoice. At $0.00") {
		t.Errorf("never invoiced: %q", next)
	}
	d.Detail = "void"
	if _, next := describePickupDiscrepancy(d, currency.For("USD")); !strings.Contains(next, "voided before the handoff") {
		t.Errorf("voided: %q", next)
	}
}
