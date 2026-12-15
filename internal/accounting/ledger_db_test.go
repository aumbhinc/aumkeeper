package accounting_test

// Books 13 (#585) against a real database: a trial balance whose two
// columns agree, an account ledger whose opening plus movement equals its
// closing across a period boundary, a reversal and a rename, a CSV whose
// totals match the report, and refusals for people without access.

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/repository"
)

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestTrialBalanceBothSidesAgree(t *testing.T) {
	pool := booksPool(t, "books_trial")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	open := date(2026, 12, 1)

	// Cash $10,000 and inventory $5,000 against payables $3,000 and
	// capital $12,000.
	if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: open, SourceKey: "opening", PostedBy: owner, Lines: []accounting.Line{
		{AccountID: a.id("1100"), DebitCents: 1000000}, {AccountID: a.id("1160"), DebitCents: 500000},
		{AccountID: a.id("2100"), CreditCents: 300000}, {AccountID: a.id("3100"), CreditCents: 1200000}}}); err != nil {
		t.Fatal(err)
	}
	// A journal that was never posted must not count.
	var draft int64
	if err := pool.QueryRow(ctx, `INSERT INTO accounting_journals (workspace_id, entry_date, source_key) VALUES ($1, $2, 'draft') RETURNING id`,
		a.ws, open).Scan(&draft); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents, credit_cents)
		VALUES ($1, $2, $3, 99900, 0), ($1, $2, $4, 0, 99900)`, a.ws, draft, a.id("1100"), a.id("3100")); err != nil {
		t.Fatal(err)
	}

	tb, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, open)
	if err != nil {
		t.Fatal(err)
	}
	if tb.TotalDebit != 1500000 || tb.TotalCredit != 1500000 || len(tb.Rows) != 4 {
		t.Fatalf("debits %d, credits %d, %d rows; want 1500000 on both sides over 4 accounts", tb.TotalDebit, tb.TotalCredit, len(tb.Rows))
	}
	want := map[string][2]int64{"1100": {1000000, 0}, "1160": {500000, 0}, "2100": {0, 300000}, "3100": {0, 1200000}}
	for _, r := range tb.Rows {
		if w, ok := want[r.Code]; !ok || r.Debit != w[0] || r.Credit != w[1] {
			t.Errorf("%s %s: debit %d credit %d", r.Code, r.Name, r.Debit, r.Credit)
		}
	}

	// Contra accounts fall in the column opposite to their group: $2,000
	// depreciation (asset contra, credit) and a $500 owner draw (equity
	// contra, debit) paid from cash.
	later := date(2026, 12, 20)
	post := func(key string, lines ...accounting.Line) {
		t.Helper()
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: later, SourceKey: key, Lines: lines}); err != nil {
			t.Fatal(err)
		}
	}
	post("depreciation", accounting.Line{AccountID: a.id("6350"), DebitCents: 200000}, accounting.Line{AccountID: a.id("1280"), CreditCents: 200000})
	post("draw", accounting.Line{AccountID: a.id("3160"), DebitCents: 50000}, accounting.Line{AccountID: a.id("1100"), CreditCents: 50000})
	tb, err = accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, later)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int64{}
	for _, r := range tb.Rows {
		got[r.Code] = [2]int64{r.Debit, r.Credit}
	}
	if got["1280"] != [2]int64{0, 200000} || got["3160"] != [2]int64{50000, 0} || got["1100"] != [2]int64{950000, 0} {
		t.Errorf("contra rows: depreciation %v, draws %v, cash %v", got["1280"], got["3160"], got["1100"])
	}
	if tb.TotalDebit != 1700000 || tb.TotalCredit != 1700000 {
		t.Errorf("after contra postings: debits %d, credits %d; want 1700000", tb.TotalDebit, tb.TotalCredit)
	}
	// The cutoff: the day before the later postings shows the opening
	// only, and the day before the opening shows nothing.
	if tb, err = accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, later.AddDate(0, 0, -1)); err != nil || tb.TotalDebit != 1500000 {
		t.Errorf("the day before: %d, %v", tb.TotalDebit, err)
	}
	if tb, err = accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, open.AddDate(0, 0, -1)); err != nil || len(tb.Rows) != 0 || tb.TotalDebit != 0 {
		t.Errorf("before the opening: %d rows, %d, %v", len(tb.Rows), tb.TotalDebit, err)
	}
	// A cutoff given in local time keeps its local day: 11pm on 30 Nov in
	// New York is still before the opening, though it is 1 Dec in UTC.
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if tb, err = accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, time.Date(2026, 11, 30, 23, 0, 0, 0, ny)); err != nil || len(tb.Rows) != 0 {
		t.Errorf("local cutoff: %d rows, %v", len(tb.Rows), err)
	}
}

func TestAccountLedgerOpeningMovementClosing(t *testing.T) {
	pool := booksPool(t, "books_ledger")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	checking := a.id("1110")

	post := func(day time.Time, key string, by, reverses int64, lines ...accounting.Line) int64 {
		t.Helper()
		id, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: key, Description: key,
			PostedBy: by, Reverses: reverses, Lines: lines})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	in := func(cents int64, against string) []accounting.Line {
		return []accounting.Line{{AccountID: checking, DebitCents: cents}, {AccountID: a.id(against), CreditCents: cents}}
	}
	out := func(cents int64, against string) []accounting.Line {
		return []accounting.Line{{AccountID: a.id(against), DebitCents: cents}, {AccountID: checking, CreditCents: cents}}
	}
	// November: $10,000 capital in, $1,500 rent out. December: a $400
	// sale, its reversal, and a $250 sale. January: $100 more.
	post(date(2026, 11, 20), "capital", owner, 0, in(1000000, "3100")...)
	post(date(2026, 11, 25), "receipt:1", owner, 0, out(150000, "6150")...)
	sale := post(date(2026, 12, 3), "pos-sale:1", owner, 0, in(40000, "4100")...)
	reversal := post(date(2026, 12, 5), "pos-sale-reversal:1", owner, sale, out(40000, "4100")...)
	// The account is renamed mid-period; its ID and history stay.
	if err := accounting.RenameAccount(ctx, pool, a.ws, owner, checking, "Main checking"); err != nil {
		t.Fatal(err)
	}
	post(date(2026, 12, 12), "pos-sale:2", 0, 0, in(25000, "4100")...)
	post(date(2027, 1, 2), "pos-sale:3", owner, 0, in(10000, "4100")...)

	december := accounting.LedgerFilter{AccountID: checking, From: date(2026, 12, 1), To: date(2026, 12, 31)}
	led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, december)
	if err != nil {
		t.Fatal(err)
	}
	if led.Opening != 850000 || led.Debits != 65000 || led.Credits != 40000 || led.Closing != 875000 {
		t.Fatalf("december: %s", led.Describe())
	}
	if led.Opening+led.Debits-led.Credits != led.Closing {
		t.Errorf("opening plus movement is not closing: %s", led.Describe())
	}
	if led.Account.ID != checking || led.Account.Name != "Main checking" || led.Account.Code != "1110" {
		t.Errorf("account after rename: %+v", led.Account)
	}
	if len(led.Entries) != 3 {
		t.Fatalf("%d december entries", len(led.Entries))
	}
	for i, wantBalance := range []int64{890000, 850000, 875000} {
		if led.Entries[i].Balance != wantBalance {
			t.Errorf("entry %d (%s): running balance %d, want %d", i, led.Entries[i].SourceKey, led.Entries[i].Balance, wantBalance)
		}
	}
	// The sale and its reversal point at each other.
	s, r := led.Entries[0], led.Entries[1]
	if s.JournalID != sale || !slices.Equal(s.ReversedBy, []int64{reversal}) || s.Reverses != 0 || s.Debit != 40000 || s.PostedBy != owner {
		t.Errorf("sale entry: %+v", s)
	}
	if r.JournalID != reversal || r.Reverses != sale || len(r.ReversedBy) != 0 || r.Credit != 40000 || !r.Date.Equal(date(2026, 12, 5)) {
		t.Errorf("reversal entry: %+v", r)
	}

	// Periods chain: November's closing is December's opening, December's
	// closing is January's opening, and the trial balance agrees.
	nov, err := accounting.AccountLedger(ctx, pool, a.ws, owner, accounting.LedgerFilter{AccountID: checking, To: date(2026, 11, 30)})
	if err != nil {
		t.Fatal(err)
	}
	jan, err := accounting.AccountLedger(ctx, pool, a.ws, owner, accounting.LedgerFilter{AccountID: checking, From: date(2027, 1, 1), To: date(2027, 1, 31)})
	if err != nil {
		t.Fatal(err)
	}
	if nov.Opening != 0 || nov.Closing != led.Opening || jan.Opening != led.Closing || jan.Closing != 885000 {
		t.Errorf("chain: november %s; january %s", nov.Describe(), jan.Describe())
	}
	tb, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, date(2026, 12, 31))
	if err != nil {
		t.Fatal(err)
	}
	var onTrial int64 = -1
	for _, row := range tb.Rows {
		if row.ID == checking {
			onTrial = row.Debit
		}
	}
	if onTrial != led.Closing {
		t.Errorf("trial balance shows checking at %d, ledger closes at %d", onTrial, led.Closing)
	}

	// Filters narrow the list, never the balances.
	bySource := december
	bySource.SourcePrefix = "pos-sale:"
	f, err := accounting.AccountLedger(ctx, pool, a.ws, owner, bySource)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) != 2 || f.Entries[0].SourceKey != "pos-sale:1" || f.Entries[1].SourceKey != "pos-sale:2" ||
		f.Entries[0].Balance != 890000 || f.Entries[1].Balance != 875000 || f.Opening != 850000 || f.Closing != 875000 {
		t.Errorf("by source: %+v; %s", f.Entries, f.Describe())
	}
	byActor := december
	byActor.PostedBy = owner
	if f, err = accounting.AccountLedger(ctx, pool, a.ws, owner, byActor); err != nil || len(f.Entries) != 2 || f.Closing != 875000 {
		t.Errorf("by actor: %d entries, %v", len(f.Entries), err)
	}
	none := december
	none.SourcePrefix = "payroll:"
	if f, err = accounting.AccountLedger(ctx, pool, a.ws, owner, none); err != nil || len(f.Entries) != 0 || f.Opening != 850000 || f.Closing != 875000 {
		t.Errorf("no matching entries: %d entries, %s, %v", len(f.Entries), f.Describe(), err)
	}

	// A credit-side account states its balance on the credit side.
	capital, err := accounting.AccountLedger(ctx, pool, a.ws, owner, accounting.LedgerFilter{AccountID: a.id("3100"), From: date(2026, 12, 1), To: date(2026, 12, 31)})
	if err != nil || capital.Opening != 1000000 || capital.Closing != 1000000 || len(capital.Entries) != 0 {
		t.Errorf("capital: %s, %v", capital.Describe(), err)
	}
	rev, err := accounting.AccountLedger(ctx, pool, a.ws, owner, accounting.LedgerFilter{AccountID: a.id("4100"), To: date(2026, 12, 31)})
	if err != nil || rev.Closing != 25000 || len(rev.Entries) != 3 || rev.Entries[2].Balance != 25000 {
		t.Errorf("revenue: %s, %v", rev.Describe(), err)
	}

	// A period that ends before it starts, or has no end, is refused.
	for _, bad := range []accounting.LedgerFilter{
		{AccountID: checking, From: date(2026, 12, 31), To: date(2026, 12, 1)},
		{AccountID: checking, From: date(2026, 12, 1)},
		{To: date(2026, 12, 1)},
	} {
		if _, err := accounting.AccountLedger(ctx, pool, a.ws, owner, bad); !errors.Is(err, accounting.ErrBadPeriod) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestTrialBalanceExportAndAccess(t *testing.T) {
	pool := booksPool(t, "books_trial_access")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	day := date(2026, 12, 15)
	if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: "opening", PostedBy: owner, Lines: []accounting.Line{
		{AccountID: a.id("1100"), DebitCents: 1000000}, {AccountID: a.id("1160"), DebitCents: 500000},
		{AccountID: a.id("2100"), CreditCents: 300000}, {AccountID: a.id("3100"), CreditCents: 1200000}}}); err != nil {
		t.Fatal(err)
	}
	// A name a spreadsheet would run as a formula.
	if err := accounting.RenameAccount(ctx, pool, a.ws, owner, a.id("1160"), "=SUM(A1:A9)"); err != nil {
		t.Fatal(err)
	}

	tb, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, day)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := tb.WriteCSV(&buf); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != len(tb.Rows)+2 {
		t.Fatalf("%d csv rows for %d accounts", len(records), len(tb.Rows))
	}
	cents := func(s string) int64 {
		t.Helper()
		if s == "" {
			return 0
		}
		whole, frac, ok := strings.Cut(s, ".")
		w, err1 := strconv.ParseInt(whole, 10, 64)
		f, err2 := strconv.ParseInt(frac, 10, 64)
		if !ok || len(frac) != 2 || err1 != nil || err2 != nil {
			t.Fatalf("amount %q", s)
		}
		return w*100 + f
	}
	var debit, credit int64
	for i, rec := range records[1 : len(records)-1] {
		row := tb.Rows[i]
		if cents(rec[3]) != row.Debit || cents(rec[4]) != row.Credit {
			t.Errorf("csv row %v, report row %+v", rec, row)
		}
		if strings.HasPrefix(rec[1], "=") {
			t.Errorf("formula left live in the export: %q", rec[1])
		}
		debit += cents(rec[3])
		credit += cents(rec[4])
	}
	last := records[len(records)-1]
	if debit != 1500000 || credit != 1500000 || cents(last[3]) != tb.TotalDebit || cents(last[4]) != tb.TotalCredit || last[3] != "15000.00" {
		t.Errorf("export sums %d and %d, total row %v, report %d and %d", debit, credit, last, tb.TotalDebit, tb.TotalCredit)
	}

	// Access. A member of the shop, and the owner of another shop, get
	// neither report.
	clerk, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, "clerk@trial.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, a.ws, clerk.ID); err != nil {
		t.Fatal(err)
	}
	cash := accounting.LedgerFilter{AccountID: a.id("1100"), To: day}
	for name, user := range map[string]int64{"member": int64(clerk.ID), "other shop's owner": int64(b.owner.ID), "nobody": 0} {
		if got, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, user, day); !errors.Is(err, accounting.ErrNotApprover) || len(got.Rows) != 0 {
			t.Errorf("%s read the trial balance: %v", name, err)
		}
		if got, err := accounting.AccountLedger(ctx, pool, a.ws, user, cash); !errors.Is(err, accounting.ErrNotApprover) || len(got.Entries) != 0 || got.Closing != 0 {
			t.Errorf("%s read the cash ledger: %v", name, err)
		}
	}
	// An owner can't read another shop's account through their own shop,
	// and the other shop's reports show none of this shop's postings.
	if got, err := accounting.AccountLedger(ctx, pool, b.ws, int64(b.owner.ID), cash); !errors.Is(err, accounting.ErrAccount) || got.Closing != 0 {
		t.Errorf("shop b read shop a's cash account: %v", err)
	}
	other, err := accounting.TrialBalanceAsOf(ctx, pool, b.ws, int64(b.owner.ID), day)
	if err != nil || len(other.Rows) != 0 || other.TotalDebit != 0 {
		t.Errorf("shop b's trial balance: %d rows, %v", len(other.Rows), err)
	}
	theirs, err := accounting.AccountLedger(ctx, pool, b.ws, int64(b.owner.ID), accounting.LedgerFilter{AccountID: b.id("1100"), To: day})
	if err != nil || theirs.Closing != 0 || len(theirs.Entries) != 0 {
		t.Errorf("shop b's cash ledger: %s, %v", theirs.Describe(), err)
	}
	// An admin of the shop may read both.
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, a.ws, clerk.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, int64(clerk.ID), day); err != nil || got.TotalDebit != 1500000 {
		t.Errorf("admin: %d, %v", got.TotalDebit, err)
	}
}

// The as-of day is the calendar day in the zone the caller passes (the
// workspace's), not the UTC day of the instant. 2026-12-31 23:30 in Chicago
// is 2027-01-01 05:30 UTC; the journal dated 1 January is in the UTC reading
// and out of the Chicago one.
func TestLedgerAsOfDayFollowsCallerZone(t *testing.T) {
	pool := booksPool(t, "books_ledger_zone")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	cash := a.id("1100")
	for key, day := range map[string]time.Time{"dec31": date(2026, 12, 31), "jan1": date(2027, 1, 1)} {
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: key, Description: key, PostedBy: owner,
			Lines: []accounting.Line{{AccountID: cash, DebitCents: 10000}, {AccountID: a.id("3100"), CreditCents: 10000}}}); err != nil {
			t.Fatal(err)
		}
	}
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	instant := time.Date(2026, 12, 31, 23, 30, 0, 0, chicago)
	for name, c := range map[string]struct {
		asOf   time.Time
		day    time.Time
		closed int64
	}{
		"workspace zone":           {instant, date(2026, 12, 31), 10000},
		"same instant read in UTC": {instant.UTC(), date(2027, 1, 1), 20000},
	} {
		tb, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, c.asOf)
		if err != nil {
			t.Fatal(err)
		}
		if !tb.AsOf.Equal(c.day) || tb.TotalDebit != c.closed {
			t.Errorf("%s: trial balance as of %s totals %d, want %s and %d", name, tb.AsOf.Format(time.DateOnly), tb.TotalDebit, c.day.Format(time.DateOnly), c.closed)
		}
		led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, accounting.LedgerFilter{AccountID: cash, To: c.asOf})
		if err != nil {
			t.Fatal(err)
		}
		if !led.To.Equal(c.day) || led.Closing != c.closed || len(led.Entries) != int(c.closed/10000) {
			t.Errorf("%s: ledger to %s closes at %d with %d entries, want %s and %d", name, led.To.Format(time.DateOnly), led.Closing, len(led.Entries), c.day.Format(time.DateOnly), c.closed)
		}
	}
}

// Paging: pages never drop or repeat a line, More says when another page
// follows, and the totals and running balances are the same on every page.
func TestAccountLedgerPaging(t *testing.T) {
	pool := booksPool(t, "books_ledger_paging")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	cash := a.id("1100")
	// Five postings over four days; two share a day.
	for i, d := range []time.Time{date(2026, 12, 1), date(2026, 12, 2), date(2026, 12, 2), date(2026, 12, 3), date(2026, 12, 4)} {
		cents := int64(1000 * (i + 1))
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: d, SourceKey: "pos-sale:" + strconv.Itoa(i+1), Description: "sale", PostedBy: owner,
			Lines: []accounting.Line{{AccountID: cash, DebitCents: cents}, {AccountID: a.id("4100"), CreditCents: cents}}}); err != nil {
			t.Fatal(err)
		}
	}
	base := accounting.LedgerFilter{AccountID: cash, To: date(2026, 12, 31)}
	whole, err := accounting.AccountLedger(ctx, pool, a.ws, owner, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(whole.Entries) != 5 || whole.More || whole.Next != (accounting.LedgerCursor{}) || whole.Closing != 15000 {
		t.Fatalf("unpaged: %d entries, more %v, %s", len(whole.Entries), whole.More, whole.Describe())
	}

	var got []accounting.LedgerEntry
	f := base
	f.Limit = 2
	for page, wantLen := range []int{2, 2, 1} {
		led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, f)
		if err != nil {
			t.Fatal(err)
		}
		if len(led.Entries) != wantLen || led.More != (page < 2) {
			t.Fatalf("page %d: %d entries, more %v", page, len(led.Entries), led.More)
		}
		if led.Opening != whole.Opening || led.Debits != whole.Debits || led.Credits != whole.Credits || led.Closing != whole.Closing {
			t.Errorf("page %d totals differ from the whole period: %s", page, led.Describe())
		}
		if led.More == (led.Next == accounting.LedgerCursor{}) {
			t.Errorf("page %d: more %v with cursor %+v", page, led.More, led.Next)
		}
		got = append(got, led.Entries...)
		f.After = led.Next
	}
	if !slices.EqualFunc(got, whole.Entries, func(x, y accounting.LedgerEntry) bool {
		return x.JournalID == y.JournalID && x.LineID == y.LineID && x.Balance == y.Balance && x.Debit == y.Debit
	}) {
		t.Errorf("pages joined %+v, whole list %+v", got, whole.Entries)
	}

	// A page that is exactly full and last has no more.
	exact := base
	exact.Limit = 5
	if led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, exact); err != nil || len(led.Entries) != 5 || led.More {
		t.Errorf("limit equal to the count: %d entries, more %v, %v", len(led.Entries), led.More, err)
	}
	// A cursor past the last entry gives an empty last page, still with the balances.
	past := base
	last := whole.Entries[4]
	past.After = accounting.LedgerCursor{Date: last.Date, JournalID: last.JournalID, LineID: last.LineID}
	if led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, past); err != nil || len(led.Entries) != 0 || led.More || led.Closing != 15000 {
		t.Errorf("after the last entry: %d entries, more %v, %v", len(led.Entries), led.More, err)
	}
	// Paging a filtered list.
	filtered := base
	filtered.SourcePrefix = "pos-sale:"
	filtered.Limit = 4
	if led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, filtered); err != nil || len(led.Entries) != 4 || !led.More || led.Closing != 15000 {
		t.Errorf("filtered page: %d entries, more %v, %v", len(led.Entries), led.More, err)
	}
	// Bad paging input is refused, not guessed at.
	neg := base
	neg.Limit = -1
	broken := base
	broken.After = accounting.LedgerCursor{JournalID: 1}
	for name, bad := range map[string]accounting.LedgerFilter{"negative limit": neg, "half a cursor": broken} {
		if _, err := accounting.AccountLedger(ctx, pool, a.ws, owner, bad); !errors.Is(err, accounting.ErrBadPeriod) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Above the maximum is capped, not refused.
	big := base
	big.Limit = accounting.MaxLedgerLimit + 1
	if led, err := accounting.AccountLedger(ctx, pool, a.ws, owner, big); err != nil || len(led.Entries) != 5 {
		t.Errorf("limit above the maximum: %d entries, %v", len(led.Entries), err)
	}
}
