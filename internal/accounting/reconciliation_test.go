package accounting

import (
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestDiscountedSaleReconciliation(t *testing.T) {
	_, totals, err := domain.PriceSale([]domain.PriceLine{
		{UnitCents: 1299, Quantity: 3},
		{UnitCents: 450, Quantity: 2, Discount: domain.Discount{Amount: 1}},
		{UnitCents: 999, Quantity: 1, Discount: domain.Discount{Percent: 15}},
	}, domain.Discount{Percent: 10}, domain.SaleTax{Rate: 8.25})
	if err != nil {
		t.Fatal(err)
	}
	net := totals.Subtotal - totals.OrderDiscount
	if net != 4991 || totals.Tax != 412 || totals.Total != 5403 {
		t.Fatalf("unexpected sale totals: %+v", totals)
	}
	// Known historical costs: three units at $7, two at $2, one at $5.
	cost := int64(3*700 + 2*200 + 500)
	accounts := SaleAccounts{Revenue: 1, TaxPayable: 2, Inventory: 3, COGS: 4}
	lines, err := SaleLines(accounts, net, totals.Tax, cost, []Tender{{5, 2000}, {6, 3403}})
	if err != nil {
		t.Fatal(err)
	}
	j := Journal{WorkspaceID: 1, Date: time.Now(), SourceKey: "sale:fixture", Lines: lines}
	if err := j.Validate(); err != nil {
		t.Fatal(err)
	}
	want := []Line{
		{AccountID: 5, DebitCents: 2000},
		{AccountID: 6, DebitCents: 3403},
		{AccountID: 1, CreditCents: 4991},
		{AccountID: 2, CreditCents: 412},
		{AccountID: 4, DebitCents: 3000},
		{AccountID: 3, CreditCents: 3000},
	}
	if len(lines) != len(want) {
		t.Fatalf("journal length: %d", len(lines))
	}
	for i, line := range lines {
		if line.AccountID != want[i].AccountID || line.DebitCents != want[i].DebitCents || line.CreditCents != want[i].CreditCents {
			t.Fatalf("line %d: %+v, want %+v", i, line, want[i])
		}
	}
	if net-cost != 1991 {
		t.Fatal("gross profit does not reconcile")
	}
	if _, err := SaleLines(accounts, net, totals.Tax, cost, []Tender{{5, 5402}}); err == nil {
		t.Fatal("accepted one-cent tender discrepancy")
	}
}
