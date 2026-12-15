package repository

// #546 against a real database: the opening float, pay-outs, paid-ins and
// the cash over/short at close reach the ledger, so ledger cash on hand
// follows the drawer. Skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// accountBalance is an account's balance on its normal side over every
// posted journal of the workspace, in cents.
func (f posFixture) accountBalance(t *testing.T, ws int, code string) int64 {
	t.Helper()
	var cents int64
	if err := f.pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(CASE WHEN a.normal_side = 'debit' THEN l.debit_cents - l.credit_cents ELSE l.credit_cents - l.debit_cents END), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted AND a.code = $2`, ws, code).Scan(&cents); err != nil {
		t.Fatal(err)
	}
	return cents
}

func drawerCash(t *testing.T, d domain.CashDrawer) domain.DrawerTender {
	t.Helper()
	for _, tn := range d.Tenders {
		if tn.Method == domain.PayCash {
			return tn
		}
	}
	t.Fatalf("no cash tender in %+v", d)
	return domain.DrawerTender{}
}

// Float $100, cash sale $80, pay-out $5: expected and ledger cash are
// $175. Counted $173 posts the $2 shortage, and ledger cash ends at the
// counted $173. Every retried action posts once.
func TestDrawerMovementsAndVarianceReachJournal(t *testing.T) {
	f := newPOSFixture(t, "drawer-books")
	ctx := context.Background()
	drawers := NewCashDrawerStore(f.repos)
	record := func(ws domain.Workspace, day time.Time, a domain.DrawerAction) error {
		return drawers.Record(ctx, ws.ID, ws.CreatedBy, day, a)
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	journals := func(ws int) int {
		return f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'drawer-%' AND posted`, ws)
	}

	float := domain.DrawerAction{Kind: "open", Token: "open", Cents: 10_000}
	payout := domain.DrawerAction{Kind: "paid_out", Token: "out", Cents: 500, Note: "Courier"}
	for range 2 {
		check(record(f.ws, f.day, float))
	}
	if f.accountBalance(t, f.ws.ID, "1100") != 10_000 || f.accountBalance(t, f.ws.ID, "1131") != -10_000 {
		t.Fatalf("float: cash %d, transfers %d", f.accountBalance(t, f.ws.ID, "1100"), f.accountBalance(t, f.ws.ID, "1131"))
	}
	if err := record(f.ws, f.day, domain.DrawerAction{Kind: "open", Token: "again", Cents: 9_000}); !errors.Is(err, ErrDrawerAlreadyOpen) {
		t.Fatalf("second float: %v", err)
	}

	tea := f.product(t, f.ws, "TEA", 80, 0)
	_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
		WalkIn: true, ClientToken: "drawer-sale", Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 80, Method: domain.PayCash}}, f.actor.ID, f.day)
	check(err)

	// A retried pay-out, also concurrently, is one movement and one journal.
	a, b := registerRace(func(string) error { return record(f.ws, f.day, payout) })
	check(a)
	check(b)
	check(record(f.ws, f.day, payout))
	if n := f.count(t, `SELECT COUNT(*) FROM cash_drawer_movements WHERE workspace_id = $1`, f.ws.ID); n != 1 {
		t.Fatalf("%d movements", n)
	}

	d, err := drawers.Read(ctx, f.ws.ID, f.day)
	check(err)
	cash := drawerCash(t, d)
	if cash.Expected != 17_500 || f.accountBalance(t, f.ws.ID, "1100") != cash.Expected {
		t.Fatalf("expected cash %d, ledger cash %d, want both 17500", cash.Expected, f.accountBalance(t, f.ws.ID, "1100"))
	}

	// Two people close with different tokens at once: one close, one journal.
	closing := domain.DrawerAction{Kind: "close", Review: d.Review, Note: "Two dollars short",
		Counted: map[string]int64{domain.PayCash: 17_300}}
	a, b = registerRace(func(token string) error { req := closing; req.Token = token; return record(f.ws, f.day, req) })
	if a != nil || !errors.Is(b, ErrDrawerClosed) {
		t.Fatalf("close: %v / %v", a, b)
	}
	closing.Token = "register-a"
	if err := record(f.ws, f.day, closing); err != nil && !errors.Is(err, ErrDrawerClosed) {
		t.Fatalf("close retry: %v", err)
	}
	if got := f.accountBalance(t, f.ws.ID, "1100"); got != 17_300 {
		t.Errorf("ledger cash after close %d, want the counted 17300", got)
	}
	if got := f.accountBalance(t, f.ws.ID, "6235"); got != 200 {
		t.Errorf("over/short %d, want a 200 shortage", got)
	}
	if got := f.accountBalance(t, f.ws.ID, "1131"); got != -9_500 {
		t.Errorf("drawer transfers %d, want -9500", got)
	}
	if n := journals(f.ws.ID); n != 3 {
		t.Errorf("%d drawer journals, want float, pay-out and shortage", n)
	}
	var unbalanced int
	check(f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM (SELECT journal_id FROM accounting_lines WHERE workspace_id = $1
		GROUP BY journal_id HAVING SUM(debit_cents) <> SUM(credit_cents)) x`, f.ws.ID).Scan(&unbalanced))
	if unbalanced != 0 {
		t.Errorf("%d unbalanced journals", unbalanced)
	}
	var day time.Time
	var by int64
	check(f.pool.QueryRow(ctx, `SELECT entry_date, COALESCE(posted_by, 0) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`,
		f.ws.ID, "drawer-close:"+f.day.Format(time.DateOnly)).Scan(&day, &by))
	if !day.Equal(f.day) || by != int64(f.actor.ID) {
		t.Errorf("shortage dated %v by %d", day, by)
	}

	// The other business: its owner cannot touch this drawer, and its own
	// drawer posts only to its own books.
	if err := drawers.Record(ctx, f.ws.ID, f.other.CreatedBy, f.day, domain.DrawerAction{Kind: "paid_out", Token: "x", Cents: 100, Note: "x"}); !errors.Is(err, ErrDrawerRole) {
		t.Fatalf("other owner on this drawer: %v", err)
	}
	if err := drawers.Record(ctx, f.other.ID, f.ws.CreatedBy, f.day, float); !errors.Is(err, ErrDrawerRole) {
		t.Fatalf("this owner on the other drawer: %v", err)
	}
	if n := journals(f.other.ID); n != 0 {
		t.Fatalf("other business has %d drawer journals", n)
	}
	check(record(f.other, f.day, domain.DrawerAction{Kind: "open", Token: "open", Cents: 4_000}))
	check(record(f.other, f.day, domain.DrawerAction{Kind: "paid_in", Token: "in", Cents: 1_000, Note: "Change"}))
	if f.accountBalance(t, f.other.ID, "1100") != 5_000 || f.accountBalance(t, f.ws.ID, "1100") != 17_300 {
		t.Errorf("cash: other %d, this %d", f.accountBalance(t, f.other.ID, "1100"), f.accountBalance(t, f.ws.ID, "1100"))
	}
	if f.accountBalance(t, f.other.ID, "6235") != 0 || journals(f.other.ID) != 2 || journals(f.ws.ID) != 3 {
		t.Errorf("drawer journals: other %d, this %d", journals(f.other.ID), journals(f.ws.ID))
	}

	// An overage posts the other way: next day, float $100, counted $103.
	next := f.day.AddDate(0, 0, 1)
	check(record(f.ws, next, domain.DrawerAction{Kind: "open", Token: "open", Cents: 10_000}))
	d, err = drawers.Read(ctx, f.ws.ID, next)
	check(err)
	over := domain.DrawerAction{Kind: "close", Token: "close", Review: d.Review, Note: "Three dollars over",
		Counted: map[string]int64{domain.PayCash: 10_300}}
	for range 2 {
		check(record(f.ws, next, over))
	}
	if got := f.balances(t, f.ws.ID, "drawer-close:"+next.Format(time.DateOnly)); got["1100"] != 300 || got["6235"] != -300 {
		t.Errorf("overage journal %v", got)
	}
	if got := f.accountBalance(t, f.ws.ID, "1100"); got != 17_300+10_300 {
		t.Errorf("ledger cash after the overage %d", got)
	}

	// A day that balances posts no variance journal.
	even := next.AddDate(0, 0, 1)
	check(record(f.ws, even, domain.DrawerAction{Kind: "open", Token: "open", Cents: 10_000}))
	d, err = drawers.Read(ctx, f.ws.ID, even)
	check(err)
	check(record(f.ws, even, domain.DrawerAction{Kind: "close", Token: "close", Review: d.Review, Counted: map[string]int64{domain.PayCash: 10_000}}))
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`,
		f.ws.ID, "drawer-close:"+even.Format(time.DateOnly)); n != 0 {
		t.Errorf("balanced day posted %d variance journals", n)
	}
}
