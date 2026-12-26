package repository

// #831 against a real database: cash history before the first synced drawer
// day, non-till postings to Cash on hand, and drawer days opened out of
// order. Skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// postNonTill posts a journal on source (not a till source) that moves cash
// on hand against an expense, as a bill payment from the Books would.
func (d *drawerDays) postNonTill(day time.Time, source string, cents int64) {
	d.t.Helper()
	ctx := context.Background()
	tx, err := d.f.pool.Begin(ctx)
	if err != nil {
		d.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids, err := resolveLedgerAccounts(ctx, tx, d.f.ws.ID, starterAccounts("1100", "6150"))
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(d.f.ws.ID), Date: day, SourceKey: source, Description: "Rent paid from cash on hand",
		Lines: []accounting.Line{{AccountID: ids["6150"], DebitCents: cents}, {AccountID: ids["1100"], CreditCents: cents}},
	}); err != nil {
		d.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		d.t.Fatal(err)
	}
}

func (d *drawerDays) journalsLike(pattern string) int {
	return d.f.count(d.t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE $2 AND posted`, d.f.ws.ID, pattern)
}

// $80 of cash sales were booked before the first synced open, then a $100
// float. The owner reviews $80, a stale amount is refused, the confirmed
// adjustment clears it to Opening balance equity once, and from then on
// ledger cash equals the till.
func TestCashOpeningAdjustmentClearsHistoryOnce(t *testing.T) {
	d := newDrawerDays(t, "opening-adjust")
	ctx := context.Background()
	before, d1, d2 := d.f.day.AddDate(0, 0, -2), d.f.day, d.f.day.AddDate(0, 0, 1)

	if _, err := d.drawers.CashOpening(ctx, d.f.ws.ID); !errors.Is(err, ErrOpeningNoAnchor) {
		t.Fatalf("before any synced open: %v", err)
	}
	d.cashSale(before, 80)
	d.open(d1, 10_000)
	if d.balance("1100") != 18_000 {
		t.Fatalf("cash before the adjustment %d, want 18000", d.balance("1100"))
	}
	state, err := d.drawers.CashOpening(ctx, d.f.ws.ID)
	if err != nil || state.HistoryCents != 8_000 || state.Adjusted || !state.Anchor.Equal(d1) {
		t.Fatalf("opening state %+v, %v", state, err)
	}

	// Another business's owner cannot adjust this one; a stale amount is refused.
	if _, err := d.drawers.AdjustCashOpening(ctx, d.f.ws.ID, d.f.other.CreatedBy, 8_000, 0); !errors.Is(err, ErrDrawerRole) {
		t.Fatalf("other owner: %v", err)
	}
	// An admin is refused: only the owner confirms the adjustment.
	setRole := func(role string) {
		t.Helper()
		if _, err := d.f.pool.Exec(ctx, `UPDATE workspace_members SET role = $3 WHERE workspace_id = $1 AND user_id = $2`,
			d.f.ws.ID, d.f.ws.CreatedBy, role); err != nil {
			t.Fatal(err)
		}
	}
	setRole("admin")
	if _, err := d.drawers.AdjustCashOpening(ctx, d.f.ws.ID, d.f.ws.CreatedBy, 8_000, 0); !errors.Is(err, ErrDrawerRole) {
		t.Fatalf("admin: %v", err)
	}
	setRole("owner")
	if _, err := d.drawers.AdjustCashOpening(ctx, d.f.ws.ID, d.f.ws.CreatedBy, 7_999, 0); !errors.Is(err, ErrOpeningChanged) {
		t.Fatalf("stale amount: %v", err)
	}
	if d.journalsLike("drawer-opening-adjustment") != 0 || d.balance("1100") != 18_000 {
		t.Fatalf("a refused adjustment posted something: cash %d", d.balance("1100"))
	}

	// Confirmed, also twice at once and again later: one journal.
	a, b := registerRace(func(string) error {
		_, err := d.drawers.AdjustCashOpening(ctx, d.f.ws.ID, d.f.ws.CreatedBy, 8_000, 0)
		return err
	})
	if a != nil || b != nil {
		t.Fatalf("concurrent confirm: %v / %v", a, b)
	}
	if _, err := d.drawers.AdjustCashOpening(ctx, d.f.ws.ID, d.f.ws.CreatedBy, 0, 0); err != nil {
		t.Fatalf("repeat confirm: %v", err)
	}
	if n := d.journalsLike("drawer-opening-adjustment"); n != 1 {
		t.Fatalf("%d adjustment journals, want 1", n)
	}
	if d.balance("1100") != 10_000 || d.balance("3190") != -8_000 {
		t.Fatalf("after adjustment: cash %d, opening equity %d (debit balance shows negative)", d.balance("1100"), d.balance("3190"))
	}
	state, err = d.drawers.CashOpening(ctx, d.f.ws.ID)
	if err != nil || state.HistoryCents != 0 || !state.Adjusted {
		t.Fatalf("state after adjustment %+v, %v", state, err)
	}
	if got, want := d.f.journalDate(t, d.f.ws.ID, "drawer-opening-adjustment"), d1.AddDate(0, 0, -1); !got.Equal(want) {
		t.Errorf("adjustment dated %v, want the day before the anchor %v", got, want)
	}

	// The till and the ledger agree, and the next open posts nothing.
	d.close(d1, 10_000)
	d.open(d2, 10_000)
	if d.balance("1100") != 10_000 || d.floatJournals() != 1 || d.expected(d2) != 10_000 {
		t.Errorf("next day: cash %d, %d float journals, till %d", d.balance("1100"), d.floatJournals(), d.expected(d2))
	}

	// Another business with no history has nothing to adjust.
	other := newDrawerDays(t, "opening-adjust-none")
	other.open(other.f.day, 5_000)
	if st, err := other.drawers.CashOpening(ctx, other.f.ws.ID); err != nil || st.HistoryCents != 0 {
		t.Fatalf("no history: %+v, %v", st, err)
	}
	if _, err := other.drawers.AdjustCashOpening(ctx, other.f.ws.ID, other.f.ws.CreatedBy, 0, 0); err != nil {
		t.Fatalf("nothing to adjust: %v", err)
	}
	if other.journalsLike("drawer-opening-adjustment") != 0 {
		t.Errorf("a zero adjustment posted a journal")
	}
}

// A payment the user posts to Cash on hand outside the till (a bill, a
// vendor payment) between two opens does not move the till baseline: the
// next open with the same float posts nothing, and the payment stays in the
// books as recorded.
func TestDrawerBaselineIgnoresNonTillCashPostings(t *testing.T) {
	d := newDrawerDays(t, "drawer-nontill")
	d1, d2 := d.f.day, d.f.day.AddDate(0, 0, 1)
	d.open(d1, 10_000)
	d.close(d1, 10_000)
	d.postNonTill(d1, "bill-payment:900", 3_000)
	if d.balance("1100") != 7_000 {
		t.Fatalf("cash after the bill payment %d, want 7000", d.balance("1100"))
	}
	d.open(d2, 10_000)
	if d.balance("1100") != 7_000 || d.floatJournals() != 1 || d.balance("1131") != -10_000 {
		t.Errorf("next open: cash %d, %d float journals, transfers %d; the bill payment must not be swept or repeated",
			d.balance("1100"), d.floatJournals(), d.balance("1131"))
	}
}

// A day opened before the anchor is history: no float, no pay-out and no
// variance journal. A gap day opened after a later one is history too. An
// unclosed day posts no variance; the next float books the difference to
// the drawer transfers account, not to over/short.
func TestDrawerOutOfOrderAndUnclosedDays(t *testing.T) {
	t.Run("before the anchor", func(t *testing.T) {
		d := newDrawerDays(t, "drawer-before-anchor")
		d1, d2 := d.f.day.AddDate(0, 0, -1), d.f.day
		d.open(d2, 10_000)
		d.open(d1, 5_000) // opened late, earlier than the anchor
		d.cashSale(d1, 80)
		d.do(d1, drawerOut(500))
		d.close(d1, 5_000) // short, with a note: still no journal
		if n := d.journalsLike("drawer-%"); n != 1 {
			t.Errorf("%d drawer journals, want only day two's float", n)
		}
		if d.balance("1100") != 10_000+8_000 || d.balance("6235") != 0 {
			t.Errorf("cash %d, over/short %d; history days must not move the till", d.balance("1100"), d.balance("6235"))
		}
		st, err := d.drawers.CashOpening(context.Background(), d.f.ws.ID)
		if err != nil || st.HistoryCents != 8_000 {
			t.Errorf("history %+v, %v: the day's sale is cash before the anchor", st, err)
		}
	})

	t.Run("gap day opened late", func(t *testing.T) {
		d := newDrawerDays(t, "drawer-gap")
		d1, d2, d3 := d.f.day, d.f.day.AddDate(0, 0, 1), d.f.day.AddDate(0, 0, 2)
		d.open(d1, 10_000)
		d.close(d1, 10_000)
		d.open(d3, 12_000)
		cash, transfers := d.balance("1100"), d.balance("1131")
		d.open(d2, 7_000) // late: day three already re-pegged cash on hand
		d.do(d2, drawerOut(500))
		d.close(d2, 6_000)
		if d.balance("1100") != cash || d.balance("1131") != transfers || d.balance("6235") != 0 {
			t.Errorf("a late gap day moved the books: cash %d (was %d), transfers %d (was %d), over/short %d",
				d.balance("1100"), cash, d.balance("1131"), transfers, d.balance("6235"))
		}
		if d.balance("1100") != 12_000 {
			t.Errorf("cash %d, want day three's counted float 12000", d.balance("1100"))
		}
	})

	t.Run("unclosed day", func(t *testing.T) {
		d := newDrawerDays(t, "drawer-unclosed")
		d1, d2 := d.f.day, d.f.day.AddDate(0, 0, 1)
		d.open(d1, 10_000)
		d.cashSale(d1, 80) // never closed: expected 18000
		d.open(d2, 10_000)
		if d.balance("1100") != 10_000 || d.balance("1131") != -10_000+8_000 || d.balance("6235") != 0 {
			t.Errorf("cash %d, transfers %d, over/short %d; the uncounted $80 belongs in transfers",
				d.balance("1100"), d.balance("1131"), d.balance("6235"))
		}
	})
}

func drawerOut(cents int64) domain.DrawerAction {
	return domain.DrawerAction{Kind: "paid_out", Token: "out", Cents: cents, Note: "Courier"}
}

// journalDate is the entry date of the workspace's journal for source.
func (f posFixture) journalDate(t *testing.T, ws int, source string) time.Time {
	t.Helper()
	var day time.Time
	if err := f.pool.QueryRow(context.Background(),
		`SELECT entry_date FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`, ws, source).Scan(&day); err != nil {
		t.Fatal(err)
	}
	return day
}

// postInvoiceCash posts what #838 posts for a cash invoice payment (Dr 1100,
// Cr 1150) or its reversal (Dr 1150, Cr 1100) on the given source key.
func (d *drawerDays) postInvoiceCash(day time.Time, source string, cents int64, reversal bool) {
	d.t.Helper()
	ctx := context.Background()
	tx, err := d.f.pool.Begin(ctx)
	if err != nil {
		d.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids, err := resolveLedgerAccounts(ctx, tx, d.f.ws.ID, starterAccounts("1100", "1150"))
	if err != nil {
		d.t.Fatal(err)
	}
	cash, rec := accounting.Line{AccountID: ids["1100"], DebitCents: cents}, accounting.Line{AccountID: ids["1150"], CreditCents: cents}
	if reversal {
		cash, rec = accounting.Line{AccountID: ids["1100"], CreditCents: cents}, accounting.Line{AccountID: ids["1150"], DebitCents: cents}
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(d.f.ws.ID), Date: day, SourceKey: source, Description: "Invoice payment in cash",
		Lines: []accounting.Line{cash, rec},
	}); err != nil {
		d.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		d.t.Fatal(err)
	}
}

// A cash invoice payment taken at the counter is till cash: the next open
// with the counted float posts no float journal, and a reversal of such a
// payment is counted too.
func TestDrawerBaselineCountsCashInvoicePayments(t *testing.T) {
	d := newDrawerDays(t, "drawer-invoice-cash")
	d1, d2, d3 := d.f.day, d.f.day.AddDate(0, 0, 1), d.f.day.AddDate(0, 0, 2)
	d.open(d1, 10_000)
	d.postInvoiceCash(d1, "invoice-payment:test-1", 5_000, false)
	if d.balance("1100") != 15_000 {
		t.Fatalf("cash after the invoice payment %d, want 15000", d.balance("1100"))
	}
	d.open(d2, 15_000)
	if d.floatJournals() != 1 || d.balance("1100") != 15_000 {
		t.Errorf("day 2: %d float journals, cash %d; want 1 and 15000", d.floatJournals(), d.balance("1100"))
	}

	d.postInvoiceCash(d2, "invoice-payment-reversal:test-1", 2_000, true)
	if d.balance("1100") != 13_000 {
		t.Fatalf("cash after the reversal %d, want 13000", d.balance("1100"))
	}
	d.open(d3, 13_000)
	if d.floatJournals() != 1 || d.balance("1100") != 13_000 {
		t.Errorf("day 3: %d float journals, cash %d; want 1 and 13000", d.floatJournals(), d.balance("1100"))
	}
}
