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

// #571's Rivera Wholesale sale: $1,284 tax-free, $500 cash, $500 settled
// Zelle, $284 due, $800 cost.
func TestSplitTenderWithAmountDue(t *testing.T) {
	a := SaleAccounts{Revenue: 41, TaxPayable: 21, Inventory: 16, COGS: 51, Receivable: 15}
	lines, err := SaleLinesWithDue(a, 128400, 0, 80000, []Tender{{11, 50000}, {12, 50000}}, 28400)
	if err != nil {
		t.Fatal(err)
	}
	var debit, credit int64
	for _, l := range lines {
		debit += l.DebitCents
		credit += l.CreditCents
	}
	if debit != 208400 || credit != 208400 {
		t.Fatalf("each side should be $2,084: debit %d, credit %d", debit, credit)
	}
	want := []Line{{11, 50000, 0}, {12, 50000, 0}, {15, 28400, 0}, {41, 0, 128400}, {51, 80000, 0}, {16, 0, 80000}}
	if len(lines) != len(want) {
		t.Fatalf("lines %+v", lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, lines[i], want[i])
		}
	}
	if gross := int64(128400) - 80000; gross != 48400 {
		t.Fatalf("gross profit %d", gross)
	}
	if err := (Journal{WorkspaceID: 1, Date: time.Now(), SourceKey: "sale:571", Lines: lines}).Validate(); err != nil {
		t.Fatal(err)
	}
	// One cent short or over, a negative due, and a due with no
	// receivable account are refused.
	for name, call := range map[string]func() error{
		"short": func() error {
			_, err := SaleLinesWithDue(a, 128400, 0, 80000, []Tender{{11, 50000}, {12, 50000}}, 28399)
			return err
		},
		"over": func() error {
			_, err := SaleLinesWithDue(a, 128400, 0, 80000, []Tender{{11, 50000}, {12, 50000}}, 28401)
			return err
		},
		"negative due": func() error {
			_, err := SaleLinesWithDue(a, 128400, 0, 80000, []Tender{{11, 128500}}, -100)
			return err
		},
		"no receivable": func() error { _, err := SaleLinesWithDue(SaleAccounts{Revenue: 41}, 100, 0, 0, nil, 100); return err },
	} {
		if call() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// #536: $18 net, $0.90 tax, $20 handed over, $1.10 change. Only the $18.90
// kept is a tender.
func TestCashSaleWithChange(t *testing.T) {
	a := SaleAccounts{Revenue: 41, TaxPayable: 21, Inventory: 16, COGS: 51}
	lines, err := SaleLines(a, 1800, 90, 0, []Tender{{11, 1890}})
	if err != nil {
		t.Fatal(err)
	}
	if lines[0] != (Line{11, 1890, 0}) || lines[1] != (Line{41, 0, 1800}) || lines[2] != (Line{21, 0, 90}) {
		t.Fatalf("lines %+v", lines)
	}
	if _, err := SaleLines(a, 1800, 90, 0, []Tender{{11, 2000}}); err == nil {
		t.Fatal("recorded the $20 handed over instead of the $18.90 kept")
	}
}
