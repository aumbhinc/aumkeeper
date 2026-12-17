package repository

// #546 and #590 against a real database: card sales, a processor settlement
// with a fee, a partial and a manual bank deposit, a reversed match, a
// refund after settlement in a later period, the books' lock date and a second
// business. After every step the books are compared with balances worked out
// independently of the code under test. Skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

func (f posFixture) cardSale(t *testing.T, token string, day time.Time, price float64) domain.Order {
	t.Helper()
	p := f.product(t, f.ws, "CARD-"+token, price, 0)
	o, err := f.orders.CreateSale(context.Background(), domain.Order{WorkspaceID: f.ws.ID, OrderDate: day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: token, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: price, Method: domain.PayCard}}, f.actor.ID, day)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// refundAll refunds every line of a sale on day, quoting first as the
// owner does.
func (f posFixture) refundAll(t *testing.T, o domain.Order, token string, day time.Time) {
	t.Helper()
	ctx := context.Background()
	sale, err := f.orders.Get(ctx, f.ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	items := map[int]domain.ReturnItem{}
	for _, it := range sale.Items {
		items[it.ID] = domain.ReturnItem{Quantity: it.Quantity, Restock: true}
	}
	r := domain.SaleReversal{Token: token, Kind: domain.SaleRefund, Date: day, Reason: "Returned", Quote: true, Items: items}
	q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Quote, r.Confirmation = false, q.Confirmation
	if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r); err != nil {
		t.Fatal(err)
	}
}

func TestSettlementFeesDepositsRefundsAndPeriodClose(t *testing.T) {
	f := newPOSFixture(t, "settlement")
	ctx := context.Background()
	store := NewSettlementStore(f.repos)
	owner, outsider := f.ws.CreatedBy, f.other.CreatedBy
	d := func(n int) time.Time { return f.day.AddDate(0, 0, n) }
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// totals are debit minus credit by account code, from every posted journal.
	expect := func(when string, want map[string]int64) {
		t.Helper()
		got := f.accountTotals(t, f.ws.ID)
		for code, w := range want {
			if got[code] != w {
				t.Errorf("%s: account %s is %d, want %d (all: %v)", when, code, got[code], w, got)
			}
		}
		var unbalanced int
		check(f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM (SELECT journal_id FROM accounting_lines WHERE workspace_id = $1
			GROUP BY journal_id HAVING SUM(debit_cents) <> SUM(credit_cents)) x`, f.ws.ID).Scan(&unbalanced))
		if unbalanced != 0 {
			t.Fatalf("%s: %d unbalanced journals", when, unbalanced)
		}
	}
	position := func(when string, day time.Time, recorded, transit, fees, open int64) accounting.TrialBalance {
		t.Helper()
		p, err := store.SettlementPositionAsOf(ctx, f.ws.ID, owner, day)
		check(err)
		if p.RecordedClearingCents != recorded || p.InTransitCents != transit || p.FeesCents != fees || p.UnexplainedCents != 0 {
			t.Errorf("%s: position %+v, want recorded %d, in transit %d, fees %d, unexplained 0", when, p, recorded, transit, fees)
		}
		var remaining int64
		for _, o := range p.Open {
			remaining += o.RemainingCents
		}
		if remaining != open {
			t.Errorf("%s: open settlements hold %d, want %d", when, remaining, open)
		}
		tb, err := accounting.TrialBalanceAsOf(ctx, f.pool, int64(f.ws.ID), int64(owner), day)
		check(err)
		if tb.TotalDebit != tb.TotalCredit {
			t.Errorf("%s: trial balance debits %d, credits %d", when, tb.TotalDebit, tb.TotalCredit)
		}
		return tb
	}

	// Two card sales on day 0: $100 and $50, no tax.
	saleA := f.cardSale(t, "card-a", d(0), 100)
	f.cardSale(t, "card-b", d(0), 50)
	expect("two card sales", map[string]int64{"1141": 15_000, "4090": -15_000})

	// The processor settles $100 of them on day 1 with a $3 fee: $97 net.
	s1 := SettlementInput{Provider: "stripe", Reference: "po_001", SettledOn: d(1), GrossCents: 10_000, FeeCents: 300, NetCents: 9_700}
	res, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{s1})
	check(err)
	s1ID := res[0].ID
	expect("settlement", map[string]int64{"1141": 5_000, "1140": 9_700, "6230": 300, "4090": -15_000, "1110": 0})
	position("after settlement", d(1), 5_000, 9_700, 300, 9_700)

	// Replays, also at once, write nothing. A different statement for the
	// same reference, a net that is one cent off, and a batch with one bad
	// statement all write nothing.
	a, b := registerRace(func(string) error {
		r, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{s1})
		if err == nil && !r[0].Replayed {
			t.Errorf("a repeated import was not reported as a replay")
		}
		return err
	})
	if a != nil || b != nil {
		t.Fatalf("replayed import: %v / %v", a, b)
	}
	journals := func() int {
		return f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'settlement:%'`, f.ws.ID)
	}
	rows := func() int {
		return f.count(t, `SELECT COUNT(*) FROM processor_settlements WHERE workspace_id = $1`, f.ws.ID)
	}
	if journals() != 1 || rows() != 1 {
		t.Fatalf("after replays: %d journals, %d settlements", journals(), rows())
	}
	changed := s1
	changed.FeeCents, changed.NetCents = 301, 9_699
	if _, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{changed}); !errors.Is(err, ErrSettlementConflict) {
		t.Errorf("changed amounts: %v", err)
	}
	off := SettlementInput{Provider: "stripe", Reference: "po_off", SettledOn: d(1), GrossCents: 10_000, FeeCents: 300, NetCents: 9_701}
	if _, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{off}); !errors.Is(err, accounting.ErrSettlementMismatch) {
		t.Errorf("one cent off: %v", err)
	}
	good := SettlementInput{Provider: "stripe", Reference: "po_batch", SettledOn: d(1), GrossCents: 100, NetCents: 100}
	if _, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{good, off}); !errors.Is(err, accounting.ErrSettlementMismatch) {
		t.Errorf("batch with a bad statement: %v", err)
	}
	if journals() != 1 || rows() != 1 {
		t.Fatalf("refused imports wrote: %d journals, %d settlements", journals(), rows())
	}
	if _, err := store.ImportSettlements(ctx, f.ws.ID, outsider, []SettlementInput{s1}); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("another business's owner imported: %v", err)
	}

	// A partial deposit of $60 on day 2; $37 is still in transit.
	m1, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: s1ID, DepositRef: "bk-001", DepositedOn: d(2), Cents: 6_000})
	check(err)
	if m1.RemainingCents != 3_700 {
		t.Errorf("remaining after a partial deposit %d", m1.RemainingCents)
	}
	expect("partial deposit", map[string]int64{"1110": 6_000, "1140": 3_700})
	position("settled, not deposited yet", d(1), 5_000, 9_700, 300, 9_700)
	position("partly deposited", d(2), 5_000, 3_700, 300, 3_700)
	if r, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: s1ID, DepositRef: "bk-001", DepositedOn: d(2), Cents: 6_000}); err != nil || !r.Replayed || r.ID != m1.ID {
		t.Errorf("replayed match: %+v, %v", r, err)
	}
	for name, c := range map[string]struct {
		m    DepositMatch
		want error
	}{
		"over by a cent":         {DepositMatch{SettlementID: s1ID, DepositRef: "bk-over", DepositedOn: d(2), Cents: 3_701}, ErrMatchOverpay},
		"before the settlement":  {DepositMatch{SettlementID: s1ID, DepositRef: "bk-early", DepositedOn: d(0), Cents: 100}, ErrMatchDate},
		"same ref, other amount": {DepositMatch{SettlementID: s1ID, DepositRef: "bk-001", DepositedOn: d(2), Cents: 5_999}, ErrMatchConflict},
		"manual without reason":  {DepositMatch{SettlementID: s1ID, DepositRef: "bk-man", DepositedOn: d(3), Cents: 100, Manual: true}, ErrMatchReason},
		"no such settlement":     {DepositMatch{SettlementID: s1ID + 999, DepositRef: "bk-x", DepositedOn: d(3), Cents: 100}, ErrSettlementNotFound},
	} {
		if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, c.m); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, outsider, DepositMatch{SettlementID: s1ID, DepositRef: "bk-out", DepositedOn: d(3), Cents: 100}); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("another business's owner matched: %v", err)
	}
	expect("refused matches wrote nothing", map[string]int64{"1110": 6_000, "1140": 3_700})

	// The rest, matched by hand with a reason, keeps actor and references.
	m2, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: s1ID, DepositRef: "bk-002", DepositedOn: d(3), Cents: 3_700,
		Manual: true, Reason: "Bank combined this with another line"})
	check(err)
	expect("settlement fully deposited", map[string]int64{"1110": 9_700, "1140": 0})
	var by int64
	var manual bool
	var reason, ref string
	check(f.pool.QueryRow(ctx, `SELECT matched_by, manual, reason, deposit_ref FROM bank_deposit_matches WHERE workspace_id = $1 AND id = $2`,
		f.ws.ID, m2.ID).Scan(&by, &manual, &reason, &ref))
	if by != int64(owner) || !manual || reason == "" || ref != "bk-002" {
		t.Errorf("manual match record: by %d manual %v reason %q ref %q", by, manual, reason, ref)
	}
	position("fully deposited", d(3), 5_000, 0, 300, 0)

	// A journal posted on day 3 before the books close, replayed after it.
	beforeClose := func() (accounting.Posted, error) {
		tx, err := f.pool.Begin(ctx)
		check(err)
		defer tx.Rollback(ctx)
		acct, err := resolveLedgerAccounts(ctx, tx, f.ws.ID, starterAccounts("1100", "6150"))
		check(err)
		p, err := accounting.PostEntry(ctx, tx, accounting.Journal{WorkspaceID: int64(f.ws.ID), Date: d(3), SourceKey: "bill-payment:before-close",
			Description: "posted before the close", Lines: []accounting.Line{{AccountID: acct["6150"], DebitCents: 100}, {AccountID: acct["1100"], CreditCents: 100}}})
		if err != nil {
			return p, err
		}
		return p, tx.Commit(ctx)
	}
	first, err := beforeClose()
	check(err)

	// Close the books through day 3 with the one lock date (#846). Nothing
	// can be posted on or before it, by this code or by any other writer.
	if err := accounting.CloseBooks(ctx, f.pool, int64(f.ws.ID), int64(outsider), d(3)); !errors.Is(err, accounting.ErrLockNotOwner) {
		t.Errorf("another business's owner closed the books: %v", err)
	}
	check(accounting.CloseBooks(ctx, f.pool, int64(f.ws.ID), int64(owner), d(3)))
	var oldTable *string
	check(f.pool.QueryRow(ctx, `SELECT to_regclass('accounting_period_closes')::text`).Scan(&oldTable))
	if oldTable != nil {
		t.Errorf("a second period-close table exists: %s", *oldTable)
	}
	late := SettlementInput{Provider: "stripe", Reference: "po_late", SettledOn: d(2), GrossCents: 1_000, NetCents: 1_000}
	_, err = store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{late})
	var closedErr *accounting.PeriodClosedError
	if !errors.Is(err, accounting.ErrPeriodClosed) || !errors.As(err, &closedErr) || !closedErr.ClosedThrough.Equal(d(3)) {
		t.Errorf("settlement in a closed period: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM processor_settlements WHERE workspace_id = $1 AND reference = 'po_late'`, f.ws.ID); n != 0 {
		t.Errorf("a refused settlement left %d rows", n)
	}
	// A replay of an old import still works after the close.
	if r, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{s1}); err != nil || !r[0].Replayed {
		t.Errorf("replay after close: %v", err)
	}
	// PostEntry refuses a new journal in the closed period.
	tx, err := f.pool.Begin(ctx)
	check(err)
	ids, err := resolveLedgerAccounts(ctx, tx, f.ws.ID, starterAccounts("1100", "6150"))
	check(err)
	_, err = accounting.PostEntry(ctx, tx, accounting.Journal{WorkspaceID: int64(f.ws.ID), Date: d(3), SourceKey: "bill-payment:closed",
		Lines: []accounting.Line{{AccountID: ids["6150"], DebitCents: 100}, {AccountID: ids["1100"], CreditCents: 100}}})
	tx.Rollback(ctx)
	if !errors.Is(err, accounting.ErrPeriodClosed) {
		t.Errorf("a journal was posted into a closed period: %v", err)
	}
	// The database guard refuses a writer that skips PostEntry, on the same
	// lock date, when it posts a balanced journal...
	rawPost := func(key string, day time.Time) error {
		t.Helper()
		tx, err := f.pool.Begin(ctx)
		check(err)
		defer tx.Rollback(ctx)
		acct, err := resolveLedgerAccounts(ctx, tx, f.ws.ID, starterAccounts("1100", "6150"))
		check(err)
		var id int64
		check(tx.QueryRow(ctx, `INSERT INTO accounting_journals (workspace_id, entry_date, source_key, description)
			VALUES ($1, $2, $3, 'raw writer') RETURNING id`, f.ws.ID, day.Format(time.DateOnly), key).Scan(&id))
		_, err = tx.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents, credit_cents)
			VALUES ($1, $2, $3, 100, 0), ($1, $2, $4, 0, 100)`, f.ws.ID, id, acct["6150"], acct["1100"])
		check(err)
		// Rolled back either way: an accepted raw journal stays out of the books.
		_, err = tx.Exec(ctx, `UPDATE accounting_journals SET posted = true WHERE workspace_id = $1 AND id = $2`, f.ws.ID, id)
		return err
	}
	if err := rawPost("raw:closed", d(3)); err == nil || !strings.Contains(err.Error(), "accounting period closed through") {
		t.Errorf("a raw writer posted into a closed period: %v", err)
	}
	if err := rawPost("raw:open", d(4)); err != nil {
		t.Errorf("the guard refused a date after the lock: %v", err)
	}
	// ...but a replay through PostEntry of a journal posted before the
	// close returns that journal: nothing is inserted or posted, so neither
	// PostEntry nor the guard refuses it.
	if again, err := beforeClose(); err != nil || !again.Replayed || again.JournalID != first.JournalID {
		t.Errorf("PostEntry replay after the close: %+v, %v", again, err)
	}
	// Another business's books stay open.
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_period_locks WHERE workspace_id = $1`, f.other.ID); n != 0 {
		t.Errorf("closing one business closed another")
	}

	// The wrong deposit match is undone by a journal on day 4, not edited.
	if err := store.ReverseMatch(ctx, f.ws.ID, owner, m2.ID, d(2), "wrong line"); !errors.Is(err, ErrMatchDate) {
		t.Errorf("reversal before the deposit: %v", err)
	}
	if err := store.ReverseMatch(ctx, f.ws.ID, owner, m2.ID, d(4), "  "); !errors.Is(err, ErrMatchReason) {
		t.Errorf("reversal without a reason: %v", err)
	}
	if err := store.ReverseMatch(ctx, f.ws.ID, outsider, m2.ID, d(4), "x"); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("another business's owner reversed: %v", err)
	}
	for range 2 {
		check(store.ReverseMatch(ctx, f.ws.ID, owner, m2.ID, d(4), "Matched to the wrong bank line"))
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND reverses_journal_id IS NOT NULL`,
		f.ws.ID, "settlement-deposit-reversal:"+strconv.FormatInt(m2.ID, 10)); n != 1 {
		t.Errorf("%d reversal journals, want 1 linked to the original", n)
	}
	expect("match reversed", map[string]int64{"1110": 6_000, "1140": 3_700})
	position("while the match stood", d(3), 5_000, 0, 300, 0)
	position("after the reversal", d(4), 5_000, 3_700, 300, 3_700)
	if _, err := f.pool.Exec(ctx, `UPDATE bank_deposit_matches SET cents = cents + 1 WHERE workspace_id = $1 AND id = $2`, f.ws.ID, m1.ID); err == nil {
		t.Errorf("a match amount was edited")
	}
	if _, err := f.pool.Exec(ctx, `UPDATE processor_settlements SET fee_cents = 0, net_cents = 10000 WHERE workspace_id = $1`, f.ws.ID); err == nil {
		t.Errorf("a settlement was edited")
	}
	_, err = store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: s1ID, DepositRef: "bk-002b", DepositedOn: d(4), Cents: 3_700})
	check(err)
	expect("rematched", map[string]int64{"1110": 9_700, "1140": 0})

	// A refund of the first $100 sale on day 5 is not netted by the
	// processor yet: recorded clearing goes negative, and a later sale and
	// settlement bring it back to zero.
	f.refundAll(t, saleA, "refund-a", d(5))
	expect("refund after settlement", map[string]int64{"1141": -5_000, "4090": -5_000})
	position("refund not netted yet", d(5), -5_000, 0, 300, 0)
	f.cardSale(t, "card-c", d(6), 200)
	expect("third sale", map[string]int64{"1141": 15_000, "4090": -25_000})
	s2 := SettlementInput{Provider: "stripe", Reference: "po_002", SettledOn: d(7), GrossCents: 25_000, RefundCents: 10_000, FeeCents: 750, NetCents: 14_250}
	res, err = store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{s2})
	check(err)
	expect("second settlement", map[string]int64{"1141": 0, "1140": 14_250, "6230": 1_050})
	position("second settlement", d(7), 0, 14_250, 1_050, 14_250)
	_, err = store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: res[0].ID, DepositRef: "bk-003", DepositedOn: d(8), Cents: 14_250})
	check(err)

	// Independent expected values: $350 charged, $100 refunded, $10.50 of
	// fees. The bank holds $239.50, revenue is $250.00 and nothing is stuck
	// in clearing or in transit.
	expect("final", map[string]int64{"1110": 23_950, "1141": 0, "1140": 0, "6230": 1_050, "4090": -25_000})
	tb := position("final", d(8), 0, 0, 1_050, 0)
	final, err := store.SettlementPositionAsOf(ctx, f.ws.ID, owner, d(8))
	check(err)
	if final.SettledNetCents != 23_950 || final.MatchedCents != 23_950 {
		t.Errorf("records: settled %d, matched %d, want both 23950", final.SettledNetCents, final.MatchedCents)
	}
	var revenue, bank int64
	for _, r := range tb.Rows {
		switch r.Code {
		case "4090":
			revenue = r.Credit - r.Debit
		case "1110":
			bank = r.Debit - r.Credit
		}
	}
	if revenue-1_050 != bank {
		t.Errorf("profit before cost %d does not equal the cash the processor paid %d", revenue-1_050, bank)
	}

	// The other business sees none of it.
	if _, err := store.SettlementPositionAsOf(ctx, f.ws.ID, outsider, d(8)); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("another business's owner read this position: %v", err)
	}
	p, err := store.SettlementPositionAsOf(ctx, f.other.ID, outsider, d(8))
	check(err)
	if p.RecordedClearingCents != 0 || p.InTransitCents != 0 || p.FeesCents != 0 || p.SettledNetCents != 0 || len(p.Open) != 0 {
		t.Errorf("the other business's position: %+v", p)
	}
	if _, err := store.MatchDeposit(ctx, f.other.ID, outsider, DepositMatch{SettlementID: s1ID, DepositRef: "bk-x", DepositedOn: d(8), Cents: 1}); !errors.Is(err, ErrSettlementNotFound) {
		t.Errorf("matching another business's settlement: %v", err)
	}
	if err := store.ReverseMatch(ctx, f.other.ID, outsider, m1.ID, d(8), "x"); !errors.Is(err, ErrMatchNotFound) {
		t.Errorf("reversing another business's match: %v", err)
	}
}

// First-time imports and deposit matches racing each other: one settlement
// and one journal, and two matches can never take more than the net (#546).
// Then the business can still be deleted with its settlement records.
func TestSettlementRacesAndWorkspaceDeletion(t *testing.T) {
	f := newPOSFixture(t, "settlement-race")
	ctx := context.Background()
	store := NewSettlementStore(f.repos)
	owner := f.ws.CreatedBy
	day := f.day.AddDate(0, 0, 1)
	s := SettlementInput{Provider: "stripe", Reference: "po_race", SettledOn: day, GrossCents: 10_000, FeeCents: 300, NetCents: 9_700}
	var settlementID int64
	var replays int
	var mu sync.Mutex // both goroutines record their result
	a, b := registerRace(func(string) error {
		r, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{s})
		if err == nil {
			mu.Lock()
			defer mu.Unlock()
			settlementID = r[0].ID
			if r[0].Replayed {
				replays++
			}
		}
		return err
	})
	if a != nil || b != nil {
		t.Fatalf("racing first imports: %v / %v", a, b)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM processor_settlements WHERE workspace_id = $1`, f.ws.ID); n != 1 || replays != 1 {
		t.Fatalf("racing first imports: %d settlements, %d replays, want 1 and 1", n, replays)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'settlement:%'`, f.ws.ID); n != 1 {
		t.Fatalf("racing first imports: %d journals, want 1", n)
	}
	// Two $60 deposits against a $97 net: one fits, the other is refused.
	a, b = registerRace(func(token string) error {
		_, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: settlementID, DepositRef: token, DepositedOn: day, Cents: 6_000})
		return err
	})
	if a != nil || !errors.Is(b, ErrMatchOverpay) {
		t.Fatalf("racing matches: %v / %v, want one match and ErrMatchOverpay", a, b)
	}
	if n := f.count(t, `SELECT COALESCE(SUM(cents), 0)::int FROM bank_deposit_matches WHERE workspace_id = $1`, f.ws.ID); n != 6_000 {
		t.Fatalf("matched %d cents, want 6000", n)
	}
	// Outside the business's deletion, no settlement record can be deleted: a
	// deleted match or deposit would free its cents to be matched again while its
	// journal stays posted, counting the deposit twice.
	for _, q := range []string{
		`DELETE FROM bank_deposit_matches WHERE workspace_id = $1`,
		`DELETE FROM bank_deposits WHERE workspace_id = $1`,
		`DELETE FROM processor_settlements WHERE workspace_id = $1`,
	} {
		if _, err := f.pool.Exec(ctx, q, f.ws.ID); err == nil || !strings.Contains(err.Error(), "deleted only with their business") {
			t.Errorf("%s: %v, want the delete refused", q, err)
		}
	}
	if n := f.count(t, `SELECT COALESCE(SUM(cents), 0)::int FROM bank_deposit_matches WHERE workspace_id = $1`, f.ws.ID); n != 6_000 {
		t.Fatalf("after refused deletes, matched %d cents, want 6000", n)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: settlementID, DepositRef: "after-delete", DepositedOn: day, Cents: 6_000}); !errors.Is(err, ErrMatchOverpay) {
		t.Fatalf("a second $60 against the $37 left: %v, want ErrMatchOverpay", err)
	}
	if err := DeleteWorkspace(ctx, f.repos, f.ws.ID, "settlement-race@example.test"); err != nil {
		t.Fatalf("deleting a business with settlement records: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM processor_settlements WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Errorf("%d settlements outlived their business", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM bank_deposit_matches WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Errorf("%d deposit matches outlived their business", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM bank_deposits WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Errorf("%d bank deposits outlived their business", n)
	}
}

// One bank deposit is recorded once and counted once (#546 review of #851):
// two settlements cannot both claim the same $97 deposit, a deposit that
// pays out two settlements is matched with its stated total, and the
// database refuses a writer that skips MatchDeposit. A member of the
// business, not only another business's owner, is refused.
func TestSettlementBankDepositCountedOnce(t *testing.T) {
	f := newPOSFixture(t, "settlement-deposit")
	ctx := context.Background()
	store := NewSettlementStore(f.repos)
	owner := f.ws.CreatedBy
	d := func(n int) time.Time { return f.day.AddDate(0, 0, n) }
	statement := func(ref string) SettlementInput {
		return SettlementInput{Provider: "stripe", Reference: ref, SettledOn: d(1), GrossCents: 10_000, FeeCents: 300, NetCents: 9_700}
	}
	res, err := store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{statement("po_a"), statement("po_b"), statement("po_c")})
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := res[0].ID, res[1].ID, res[2].ID
	bank := func(when string, want int64) {
		t.Helper()
		if got := f.accountTotals(t, f.ws.ID)["1110"]; got != want {
			t.Errorf("%s: bank 1110 is %d, want %d", when, got, want)
		}
	}

	// A $97 deposit matches po_a; the same deposit cannot also pay po_b.
	m1, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: a, DepositRef: "BANK-DEP-1", DepositedOn: d(2), Cents: 9_700})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: b, DepositRef: "BANK-DEP-1", DepositedOn: d(2), Cents: 9_700}); !errors.Is(err, ErrDepositOvermatched) {
		t.Errorf("one deposit matched to a second settlement: %v", err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: b, DepositRef: "BANK-DEP-1", DepositedOn: d(2), Cents: 9_700, DepositTotalCents: 19_400}); !errors.Is(err, ErrMatchConflict) {
		t.Errorf("a recorded deposit was restated with a larger total: %v", err)
	}
	bank("one deposit, claimed twice", 9_700)

	// A $194 deposit that pays po_b and po_c, each matched with its total.
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: b, DepositRef: "BANK-DEP-2", DepositedOn: d(2), Cents: 9_700, DepositTotalCents: 19_400}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: c, DepositRef: "BANK-DEP-2", DepositedOn: d(3), Cents: 9_700, DepositTotalCents: 19_400}); !errors.Is(err, ErrMatchConflict) {
		t.Errorf("same deposit, other date: %v", err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: c, DepositRef: "BANK-DEP-2", DepositedOn: d(2), Cents: 9_700, DepositTotalCents: 19_500}); !errors.Is(err, ErrMatchConflict) {
		t.Errorf("same deposit, other total: %v", err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: c, DepositRef: "BANK-DEP-2", DepositedOn: d(2), Cents: 9_700, DepositTotalCents: 19_400}); err != nil {
		t.Fatal(err)
	}
	bank("two deposits, three settlements", 29_100)
	if n := f.count(t, `SELECT COUNT(*) FROM bank_deposits WHERE workspace_id = $1`, f.ws.ID); n != 2 {
		t.Errorf("%d bank deposits recorded, want 2", n)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: a, DepositRef: "BANK-DEP-3", DepositedOn: d(2), Cents: 9_701, DepositTotalCents: 9_700}); !errors.Is(err, ErrSettlementInput) {
		t.Errorf("a match larger than its own deposit: %v", err)
	}

	// A writer that skips MatchDeposit cannot overfill a deposit either.
	var depositID, journalID int64
	if err := f.pool.QueryRow(ctx, `SELECT deposit_id, journal_id FROM bank_deposit_matches WHERE workspace_id = $1 AND id = $2`, f.ws.ID, m1.ID).Scan(&depositID, &journalID); err != nil {
		t.Fatal(err)
	}
	_, err = f.pool.Exec(ctx, `INSERT INTO bank_deposit_matches (workspace_id, settlement_id, deposit_id, deposit_ref, deposited_on, cents, bank_code, journal_id, matched_by)
		VALUES ($1, $2, $3, 'BANK-DEP-1', $4, 1, '1110', $5, $6)`, f.ws.ID, b, depositID, d(2).Format(time.DateOnly), journalID, owner)
	if err == nil || !strings.Contains(err.Error(), "matches total more than the deposit") {
		t.Errorf("a raw match overfilled a deposit: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE bank_deposits SET total_cents = total_cents + 1 WHERE workspace_id = $1`, f.ws.ID); err == nil {
		t.Errorf("a recorded deposit was edited")
	}

	// Reversing the po_a match frees the deposit for the right settlement.
	if err := store.ReverseMatch(ctx, f.ws.ID, owner, m1.ID, d(2), "Deposit belongs to po_b"); err != nil {
		t.Fatal(err)
	}
	bank("after the reversal", 19_400)
	res, err = store.ImportSettlements(ctx, f.ws.ID, owner, []SettlementInput{statement("po_d")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, owner, DepositMatch{SettlementID: res[0].ID, DepositRef: "BANK-DEP-1", DepositedOn: d(2), Cents: 9_700}); err != nil {
		t.Errorf("rematching a freed deposit: %v", err)
	}
	bank("deposit rematched", 29_100)

	// A member of the business is refused, like another business's owner.
	member := newWorkspace(t, ctx, f.pool, "settlement-member-"+strconv.FormatInt(time.Now().UnixNano(), 10)+"@example.test").CreatedBy
	if _, err := f.pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, f.ws.ID, member); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportSettlements(ctx, f.ws.ID, member, []SettlementInput{statement("po_m")}); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("a member imported a settlement: %v", err)
	}
	if _, err := store.MatchDeposit(ctx, f.ws.ID, member, DepositMatch{SettlementID: a, DepositRef: "BANK-DEP-1", DepositedOn: d(2), Cents: 9_700}); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("a member matched a deposit: %v", err)
	}
	if err := store.ReverseMatch(ctx, f.ws.ID, member, m1.ID, d(2), "x"); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("a member reversed a match: %v", err)
	}
	if _, err := store.SettlementPositionAsOf(ctx, f.ws.ID, member, d(2)); !errors.Is(err, ErrSettlementRole) {
		t.Errorf("a member read the settlement position: %v", err)
	}

	// The business can still be deleted with its deposits.
	if err := DeleteWorkspace(ctx, f.repos, f.ws.ID, "settlement-deposit@example.test"); err != nil {
		t.Fatalf("deleting a business with bank deposits: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM bank_deposits WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Errorf("%d bank deposits outlived their business", n)
	}
}
