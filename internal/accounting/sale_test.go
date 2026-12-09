package accounting

import (
	"testing"
	"time"
)

func TestSaleLines(t *testing.T) {
	a := SaleAccounts{Revenue: 1, TaxPayable: 2, Inventory: 3, COGS: 4}
	lines, err := SaleLines(a, 10000, 700, 6000, []Tender{{5, 5000}, {6, 5700}})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 6 || lines[2].CreditCents != 10000 || lines[3].CreditCents != 700 || lines[4].DebitCents != 6000 || lines[5].CreditCents != 6000 {
		t.Fatalf("wrong posting: %+v", lines)
	}
	j := Journal{WorkspaceID: 1, Date: time.Now(), SourceKey: "sale:1", Lines: lines}
	if err = j.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err = SaleLines(a, 10000, 700, 6000, []Tender{{5, 10000}}); err == nil {
		t.Fatal("accepted underpayment")
	}
	if _, err = SaleLines(a, 10000, 700, -1, []Tender{{5, 10700}}); err == nil {
		t.Fatal("accepted negative cost")
	}
}
func TestFreeSale(t *testing.T) {
	lines, err := SaleLines(SaleAccounts{Inventory: 3, COGS: 4}, 0, 0, 600, nil)
	if err != nil || len(lines) != 2 {
		t.Fatalf("free sale: %v %v", lines, err)
	}
}
