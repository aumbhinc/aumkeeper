package accounting_test

// Books 14 (#455) against a real database: a direct-method cash flow
// statement whose net change equals the change in the cash accounts over
// any period, with transfers between cash accounts, a credit sale,
// depreciation and drafts left out, a refund netted, and refusals for
// people without access.

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/repository"
)

// cashBalance sums every cash account's balance (debit side) as of a day,
// straight from Balances, independently of the cash flow query.
func cashBalance(t *testing.T, ctx context.Context, q accounting.Querier, ws int64, asOf time.Time, cash map[int64]bool) int64 {
	t.Helper()
	accounts, _, err := accounting.Balances(ctx, q, ws, asOf)
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, a := range accounts {
		if cash[a.ID] {
			sum += a.Debit - a.Credit
		}
	}
	return sum
}

func TestCashFlowReconcilesToCashAccounts(t *testing.T) {
	pool := booksPool(t, "books_cash_flow")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)

	// A drawer clearing account and a subaccount of checking are cash too.
	clearing, err := accounting.CreateAccount(ctx, pool, a.ws, owner, accounting.Account{Code: "1131", Name: "Cash drawer transfers clearing", Group: 1, NormalSide: "debit"})
	if err != nil {
		t.Fatal(err)
	}
	payroll, err := accounting.CreateAccount(ctx, pool, a.ws, owner, accounting.Account{Code: "1110.1", Name: "Checking, payroll", Group: 1, NormalSide: "debit", ParentID: a.id("1110")})
	if err != nil {
		t.Fatal(err)
	}
	cash := map[int64]bool{a.id("1100"): true, a.id("1110"): true, a.id("1120"): true, a.id("1130"): true, clearing.ID: true, payroll.ID: true}

	post := func(day time.Time, key string, reverses int64, lines ...accounting.Line) int64 {
		t.Helper()
		id, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: key, Description: key,
			PostedBy: owner, Reverses: reverses, Lines: lines})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	dr := func(id, cents int64) accounting.Line { return accounting.Line{AccountID: id, DebitCents: cents} }
	cr := func(id, cents int64) accounting.Line { return accounting.Line{AccountID: id, CreditCents: cents} }
	dec := func(d int) time.Time { return date(2026, 12, d) }

	// Before the period: $10,000 capital into checking.
	post(date(2026, 11, 30), "capital", 0, dr(a.id("1110"), 1000000), cr(a.id("3100"), 1000000))
	// In December.
	post(dec(1), "opening-cash", 0, dr(a.id("1100"), 7000), cr(a.id("3190"), 7000))         // opening balances +70
	post(dec(1), "loan", 0, dr(a.id("1110"), 500000), cr(a.id("2220"), 500000))             // financing +5,000
	post(dec(2), "equipment", 0, dr(a.id("1230"), 300000), cr(a.id("1110"), 300000))        // investing -3,000
	sale := post(dec(5), "cash-sale", 0, dr(a.id("1100"), 110000), dr(a.id("5100"), 60000), // operating +1,100
		cr(a.id("4100"), 100000), cr(a.id("2130"), 10000), cr(a.id("1160"), 60000))
	post(dec(6), "credit-sale", 0, dr(a.id("1150"), 50000), cr(a.id("4100"), 50000)) // no cash
	post(dec(7), "to-bank", 0, dr(a.id("1110"), 20000), cr(a.id("1100"), 20000))     // transfer
	post(dec(7), "float", 0, dr(a.id("1100"), 10000), cr(clearing.ID, 10000))        // transfer
	post(dec(7), "to-payroll", 0, dr(payroll.ID, 5000), cr(a.id("1110"), 5000))      // transfer
	post(dec(10), "rent", 0, dr(a.id("6150"), 4000), cr(payroll.ID, 4000))           // operating -40
	post(dec(15), "loan-payment", 0, dr(a.id("2220"), 25000), dr(a.id("8100"), 1000), cr(a.id("1110"), 26000))
	post(dec(20), "draw", 0, dr(a.id("3160"), 15000), cr(a.id("1110"), 15000))                              // financing -150
	post(dec(22), "refund", sale, dr(a.id("4100"), 10000), dr(a.id("2130"), 1000), cr(a.id("1100"), 11000)) // operating -110
	post(dec(23), "depreciation", 0, dr(a.id("6350"), 2000), cr(a.id("1280"), 2000))                        // no cash
	post(dec(31), "collection", 0, dr(a.id("1110"), 50000), cr(a.id("1150"), 50000))                        // operating +500
	post(date(2027, 1, 1), "next-year", 0, dr(a.id("1100"), 99999), cr(a.id("3100"), 99999))                // after the period
	// A journal that was never posted must not count.
	var draft int64
	if err := pool.QueryRow(ctx, `INSERT INTO accounting_journals (workspace_id, entry_date, source_key) VALUES ($1, $2, 'draft') RETURNING id`,
		a.ws, dec(15)).Scan(&draft); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents, credit_cents)
		VALUES ($1, $2, $3, 77700, 0), ($1, $2, $4, 0, 77700)`, a.ws, draft, a.id("1100"), a.id("4100")); err != nil {
		t.Fatal(err)
	}

	cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, dec(1), dec(31))
	if err != nil {
		t.Fatal(err)
	}
	if cf.Opening != 1000000 || cf.Net != 311000 || cf.Closing != 1311000 || cf.Transfers != 3 {
		t.Fatalf("opening %d, net %d, closing %d, transfers %d; want 1000000, 311000, 1311000, 3", cf.Opening, cf.Net, cf.Closing, cf.Transfers)
	}
	// The statement's net change is the change in the cash accounts.
	if change := cashBalance(t, ctx, pool, a.ws, dec(31), cash) - cashBalance(t, ctx, pool, a.ws, date(2026, 11, 30), cash); change != cf.Net {
		t.Errorf("cash accounts moved %d, statement says %d", change, cf.Net)
	}
	want := map[accounting.CashActivity]map[string]int64{
		accounting.CashOperating:       {"4100": 90000, "2130": 9000, "1160": 60000, "5100": -60000, "6150": -4000, "8100": -1000, "1150": 50000},
		accounting.CashInvesting:       {"1230": -300000},
		accounting.CashFinancing:       {"2220": 475000, "3160": -15000},
		accounting.CashOpeningBalances: {"3190": 7000},
	}
	wantNet := map[accounting.CashActivity]int64{accounting.CashOperating: 144000, accounting.CashInvesting: -300000,
		accounting.CashFinancing: 460000, accounting.CashOpeningBalances: 7000}
	if len(cf.Sections) != 4 {
		t.Fatalf("%d sections, want 4", len(cf.Sections))
	}
	for _, s := range cf.Sections {
		got := map[string]int64{}
		var sum int64
		for _, r := range s.Rows {
			got[r.Code] = r.Cents
			sum += r.Cents
			if cash[r.ID] {
				t.Errorf("%s: cash account %s listed as a flow", s.Name, r.Code)
			}
		}
		if len(got) != len(want[s.Activity]) || sum != s.Net || s.Net != wantNet[s.Activity] {
			t.Errorf("%s: rows %v net %d, want %v net %d", s.Name, got, s.Net, want[s.Activity], wantNet[s.Activity])
		}
		for code, cents := range want[s.Activity] {
			if got[code] != cents {
				t.Errorf("%s %s: %d, want %d", s.Name, code, got[code], cents)
			}
		}
	}
	if r := cf.Section(accounting.CashFinancing).Rows; len(r) != 2 || r[0].Code != "2220" || r[0].Journals != 2 {
		t.Errorf("financing rows %+v: want the loan first, from 2 journals", r)
	}

	// Period boundaries: every period reconciles to the cash accounts, the
	// first and last days are inside, the day before and after are not.
	for _, p := range [][2]time.Time{
		{dec(2), dec(30)}, {dec(1), dec(1)}, {dec(31), dec(31)}, {dec(8), dec(9)}, {date(2026, 11, 30), date(2027, 1, 1)},
		{time.Time{}, dec(31)},
	} {
		cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, p[0], p[1])
		if err != nil {
			t.Fatal(err)
		}
		before := int64(0)
		if !p[0].IsZero() {
			before = cashBalance(t, ctx, pool, a.ws, p[0].AddDate(0, 0, -1), cash)
		}
		after := cashBalance(t, ctx, pool, a.ws, p[1], cash)
		if cf.Opening != before || cf.Closing != after || cf.Net != after-before {
			t.Errorf("%s to %s: opening %d closing %d net %d; cash accounts %d to %d",
				p[0].Format(time.DateOnly), p[1].Format(time.DateOnly), cf.Opening, cf.Closing, cf.Net, before, after)
		}
	}
	if cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, dec(8), dec(9)); err != nil || cf.Net != 0 || len(cf.Section(accounting.CashOperating).Rows) != 0 {
		t.Errorf("quiet days: net %d, %v", cf.Net, err)
	}
	if cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, dec(2), dec(30)); err != nil || cf.Net != 311000-7000-500000-50000 {
		t.Errorf("2 to 30 December: net %d, %v", cf.Net, err)
	}
	if _, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, dec(2), dec(1)); !errors.Is(err, accounting.ErrBadPeriod) {
		t.Errorf("reversed period: %v", err)
	}

	// Time zones: 31 Dec 23:30 in Chicago is 1 Jan in UTC; read in the
	// workspace's zone the period ends on 31 December.
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	instant := time.Date(2026, 12, 31, 23, 30, 0, 0, chicago)
	if cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, time.Date(2026, 12, 1, 0, 0, 0, 0, chicago), instant); err != nil || cf.Closing != 1311000 || !cf.To.Equal(dec(31)) {
		t.Errorf("workspace zone: closing %d to %s, %v", cf.Closing, cf.To.Format(time.DateOnly), err)
	}
	if cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, dec(1), instant.UTC()); err != nil || cf.Closing != 1311000+99999 {
		t.Errorf("same instant in UTC: closing %d, %v", cf.Closing, err)
	}
}

func TestCashFlowExportAndAccess(t *testing.T) {
	pool := booksPool(t, "books_cash_flow_access")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	day := date(2026, 12, 15)
	for key, lines := range map[string][]accounting.Line{
		"capital": {{AccountID: a.id("1110"), DebitCents: 1000000}, {AccountID: a.id("3100"), CreditCents: 1000000}},
		"rent":    {{AccountID: a.id("6150"), DebitCents: 123456}, {AccountID: a.id("1110"), CreditCents: 123456}},
	} {
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: key, PostedBy: owner, Lines: lines}); err != nil {
			t.Fatal(err)
		}
	}
	// A name a spreadsheet would run as a formula.
	if err := accounting.RenameAccount(ctx, pool, a.ws, owner, a.id("6150"), "=SUM(A1:A9)"); err != nil {
		t.Fatal(err)
	}
	cf, err := accounting.CashFlowFor(ctx, pool, a.ws, owner, day, day)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := cf.WriteCSV(&buf); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(&buf).ReadAll() // every row has the same four columns
	if err != nil {
		t.Fatal(err)
	}
	if len(records) < 4 || !strings.Contains(records[1][0], "Not audited") || !strings.Contains(records[0][2], "2026-12-15 to 2026-12-15") {
		t.Fatalf("title and note rows: %v", records[:min(len(records), 3)])
	}
	var flows []string
	for _, rec := range records[3:] {
		if rec[1] != "" {
			flows = append(flows, rec[1]+" "+rec[3])
		}
		if strings.HasPrefix(rec[2], "=") {
			t.Errorf("formula left live in the export: %q", rec[2])
		}
	}
	end := records[len(records)-3:]
	if strings.Join(flows, ",") != "6150 -1234.56,3100 10000.00" || end[0][3] != "8765.44" || end[1][3] != "0.00" || end[2][3] != "8765.44" {
		t.Errorf("export flows %v, last rows %v", flows, end)
	}

	clerk, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, "clerk@cashflow.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, a.ws, clerk.ID); err != nil {
		t.Fatal(err)
	}
	for name, user := range map[string]int64{"member": int64(clerk.ID), "other shop's owner": int64(b.owner.ID), "nobody": 0} {
		if got, err := accounting.CashFlowFor(ctx, pool, a.ws, user, day, day); !errors.Is(err, accounting.ErrNotApprover) || got.Net != 0 || len(got.Sections) != 0 {
			t.Errorf("%s read the cash flow: %v", name, err)
		}
	}
	// The other shop's statement shows none of this shop's movements.
	if got, err := accounting.CashFlowFor(ctx, pool, b.ws, int64(b.owner.ID), day, day); err != nil || got.Net != 0 || got.Closing != 0 ||
		len(got.Section(accounting.CashOperating).Rows)+len(got.Section(accounting.CashFinancing).Rows) != 0 {
		t.Errorf("shop b's cash flow: net %d closing %d, %v", got.Net, got.Closing, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, a.ws, clerk.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := accounting.CashFlowFor(ctx, pool, a.ws, int64(clerk.ID), day, day); err != nil || got.Net != 876544 {
		t.Errorf("admin: %d, %v", got.Net, err)
	}
}
