package accounting_test

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
)

// The trial balance CSV without a database: amounts as plain numbers, an
// empty cell on the side an account is not on, totals last, and names
// that look like formulas made inert.
func TestTrialBalanceCSV(t *testing.T) {
	tb := accounting.TrialBalance{
		AsOf: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		Rows: []accounting.TrialRow{
			{Account: accounting.Account{Code: "1100", Name: "Cash on hand", Group: accounting.GroupAssets}, Debit: 1000005},
			{Account: accounting.Account{Code: "3100", Name: "@capital, owner", Group: accounting.GroupEquity}, Credit: 1000005},
		},
		TotalDebit: 1000005, TotalCredit: 1000005,
	}
	var b strings.Builder
	if err := tb.WriteCSV(&b); err != nil {
		t.Fatal(err)
	}
	want := "Code,Account,Group,Debit,Credit\n" +
		"1100,Cash on hand,Assets,10000.05,\n" +
		"3100,\"'@capital, owner\",Equity,,10000.05\n" +
		",Total as of 2026-12-31,,10000.05,10000.05\n"
	if b.String() != want {
		t.Errorf("csv:\n%s\nwant:\n%s", b.String(), want)
	}
}
