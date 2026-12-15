package accounting_test

import (
	"encoding/csv"
	"fmt"
	"strconv"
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

// Account codes and names come from people. Quotes, commas and newlines
// must survive a round trip through a CSV reader, and a cell that starts
// with = + - @ (or tab) must not be left as a live formula. A plain number
// such as -12.00 stays a number.
func TestTrialBalanceCSVAwkwardCells(t *testing.T) {
	cases := []struct{ name, want string }{
		{`Bob's "Best" Parts`, `Bob's "Best" Parts`},
		{"Rent, utilities", "Rent, utilities"},
		{"Line one\nline two", "Line one\nline two"},
		{"Quote \"and\", comma\nand newline", "Quote \"and\", comma\nand newline"},
		{`=SUM(A1:A9)`, `'=SUM(A1:A9)`},
		{`+1+1`, `'+1+1`},
		{`-1+1`, `'-1+1`},
		{`@SUM(A1)`, `'@SUM(A1)`},
		{`=HYPERLINK("http://x.example","a,b")`, `'=HYPERLINK("http://x.example","a,b")`},
		{"=cmd|' /C calc'!A0\nnext", "'=cmd|' /C calc'!A0\nnext"},
		{"\tTabbed", "'\tTabbed"},
		{"-12.00", "-12.00"},
		{"Cash = on hand", "Cash = on hand"},
	}
	var rows []accounting.TrialRow
	for i, c := range cases {
		debit, credit := int64(100*(i+1)), int64(0)
		rows = append(rows, accounting.TrialRow{Account: accounting.Account{Code: c.name, Name: c.name, Group: accounting.GroupAssets}, Debit: debit, Credit: credit})
	}
	var total int64
	for _, r := range rows {
		total += r.Debit
	}
	tb := accounting.TrialBalance{AsOf: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Rows: rows, TotalDebit: total, TotalCredit: total}
	var b strings.Builder
	if err := tb.WriteCSV(&b); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(strings.NewReader(b.String())).ReadAll()
	if err != nil {
		t.Fatalf("the file does not parse back: %v\n%s", err, b.String())
	}
	if len(records) != len(cases)+2 {
		t.Fatalf("%d records for %d accounts", len(records), len(cases))
	}
	for i, c := range cases {
		rec := records[i+1]
		if len(rec) != 5 {
			t.Fatalf("%q: %d columns", c.name, len(rec))
		}
		if rec[0] != c.want || rec[1] != c.want {
			t.Errorf("%q: code %q, name %q, want %q", c.name, rec[0], rec[1], c.want)
		}
		if rec[2] != "Assets" || rec[3] != plainAmount(rows[i].Debit) || rec[4] != "" {
			t.Errorf("%q: neighbouring cells moved: %q", c.name, rec)
		}
	}
	last := records[len(records)-1]
	if last[3] != plainAmount(total) || last[4] != plainAmount(total) {
		t.Errorf("total row %q", last)
	}
}

func plainAmount(cents int64) string {
	return strconv.FormatInt(cents/100, 10) + "." + fmt.Sprintf("%02d", cents%100)
}
