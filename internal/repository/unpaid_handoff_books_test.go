package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// TestUnpaidHandoffReachesTheBooks: a guest pickup handed over unpaid with
// no invoice is invoiced in the handoff's own transaction (#1108). The sale,
// its tax, the receivable and the cost of goods post once, stock does not
// move again, a repeat or racing submit posts nothing more, another business
// can't reach the order, and a later payment clears the receivable.
func TestUnpaidHandoffReachesTheBooks(t *testing.T) {
	f := newPOSFixture(t, "unpaid-handoff")
	ctx := context.Background()
	pool := f.pool
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// The store's business day, which need not be the UTC one.
	day := today.AddDate(0, 0, -1)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, f.actor.ID, 5); err != nil {
		t.Fatal(err)
	}
	slug := "unpaid-" + suffix
	if err := SaveStorefront(ctx, pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Unpaid", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Tea sells for $5.00 and cost $2.00.
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 2, 40, 'active', true, true, 5) RETURNING id`, f.ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	flow := NewPickupWorkflowRepository(f.repos)
	invoices := NewInvoiceRepository(f.repos)
	actor := domain.User{ID: f.ws.CreatedBy}
	placed := 0
	// ready places an order for two teas ($10.00 + $0.50 tax, cost $4.00)
	// and takes it to ready.
	ready := func() int {
		t.Helper()
		placed++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee",
			Email: "ana-" + suffix + "@example.test", Phone: "555-0100", Token: fmt.Sprintf("unpaid-handoff-token-%s-%03d", suffix, placed),
			ExpectedCents: 1050, ExpectedTax: 50, UnitPrices: []int64{500}, Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		for v, action := range []string{"accept", "prepare", "ready"} {
			a := PickupAction{Action: action, Version: v, EventKey: fmt.Sprintf("unpaid-%s-%d-%s", suffix, o.ID, action), Actor: actor, EstimateMinutes: 10}
			if _, err := flow.Transition(ctx, f.ws.ID, o.ID, a); err != nil {
				t.Fatalf("order %d %s: %v", o.ID, action, err)
			}
		}
		return o.ID
	}
	handOver := func(id int, key string) PickupAction {
		return PickupAction{Action: "collect", Version: 3, EventKey: fmt.Sprintf("unpaid-%s-%d-%s", suffix, id, key), AllowUnpaid: true,
			Reason: "Pays on account", Actor: actor, BusinessDay: day, InvoiceDueDays: 30}
	}
	stock := func() int {
		t.Helper()
		return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, tea)
	}
	balances := func(ws int) map[string]int64 {
		t.Helper()
		out := f.codeBalances(t, ws)
		out["2130"] = f.codeBalance(t, ws, "2130")
		return out
	}
	moved := func(before, want map[string]int64, when string) map[string]int64 {
		t.Helper()
		now := balances(f.ws.ID)
		for code := range now {
			if got := now[code] - before[code]; got != want[code] {
				t.Errorf("%s: account %s moved %d cents, want %d", when, code, got, want[code])
			}
		}
		f.booksBalanceAsOf(t, f.ws, today, when)
		return now
	}
	journals := func(ws int) int {
		t.Helper()
		return f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted`, ws)
	}
	sale := map[string]int64{"4090": 1000, "2130": 50, "1150": 1050, "5100": 400, "1160": -400}
	otherBooks := journals(f.other.ID)
	books := balances(f.ws.ID)

	// 1. Refused submits issue nothing: another business, no reason, and
	// no unpaid tick.
	first := ready()
	if _, err := flow.Transition(ctx, f.other.ID, first, handOver(first, "outsider")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another business's handoff: %v, want ErrNotFound", err)
	}
	noReason := handOver(first, "no-reason")
	noReason.Reason = ""
	if _, err := flow.Transition(ctx, f.ws.ID, first, noReason); !errors.Is(err, ErrPickupReason) {
		t.Fatalf("handoff without a reason: %v, want ErrPickupReason", err)
	}
	notTicked := handOver(first, "not-ticked")
	notTicked.AllowUnpaid = false
	if _, err := flow.Transition(ctx, f.ws.ID, first, notTicked); !errors.Is(err, ErrPickupUnpaid) {
		t.Fatalf("handoff without the unpaid tick: %v, want ErrPickupUnpaid", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE order_id = $1`, first); n != 0 {
		t.Fatalf("refused handoffs issued %d invoices", n)
	}
	books = moved(books, nil, "refused handoffs")

	// 2. Handed over unpaid: sale, tax, receivable and cost, once.
	held := stock()
	collect := handOver(first, "collect-1")
	if _, err := flow.Transition(ctx, f.ws.ID, first, collect); err != nil {
		t.Fatal(err)
	}
	books = moved(books, sale, "unpaid handoff")
	var invoiceID int
	var status string
	var amount int64
	var issued, due, posted time.Time
	if err := pool.QueryRow(ctx, `SELECT i.id, i.status, round((i.amount - i.amount_paid) * 100)::bigint, i.issue_date, i.due_date,
		(SELECT entry_date FROM accounting_journals j WHERE j.workspace_id = i.workspace_id AND j.source_key = 'invoice-issue:' || i.id)
		FROM invoices i WHERE i.order_id = $1`, first).Scan(&invoiceID, &status, &amount, &issued, &due, &posted); err != nil {
		t.Fatal(err)
	}
	if status != domain.InvoiceStatusUnpaid || amount != 1050 || !issued.Equal(day) || !due.Equal(day.AddDate(0, 0, 30)) || !posted.Equal(day) {
		t.Errorf("invoice: %s, %d cents owed, issued %s, due %s, posted %s; want unpaid, 1050, on %s", status, amount,
			issued.Format(time.DateOnly), due.Format(time.DateOnly), posted.Format(time.DateOnly), day.Format(time.DateOnly))
	}
	if n := f.count(t, `SELECT unpaid_handoff_cents::int FROM pickup_workflows WHERE order_id = $1`, first); n != 1050 {
		t.Errorf("unpaid handoff recorded %d cents, want 1050", n)
	}

	// 3. The same submit again, and a new submit from the stale page.
	if r, err := flow.Transition(ctx, f.ws.ID, first, collect); err != nil || !r.Replayed {
		t.Errorf("repeat submit: %+v, %v", r, err)
	}
	if _, err := flow.Transition(ctx, f.ws.ID, first, handOver(first, "collect-2")); !errors.Is(err, ErrStatusChange) {
		t.Errorf("second handoff: %v, want ErrStatusChange", err)
	}
	books = moved(books, nil, "repeat submits")
	if stock() != held {
		t.Errorf("the handoff moved stock: %d, was %d", stock(), held)
	}

	// 4. A later payment clears the receivable.
	if _, err := invoices.AddPayment(ctx, f.ws.ID, invoiceID, domain.InvoicePayment{PaidOn: today, Amount: 10.50, Method: domain.PayCard, RequestKey: "unpaid-pay-" + suffix}, actor.ID); err != nil {
		t.Fatal(err)
	}
	books = moved(books, map[string]int64{"1141": 1050, "1150": -1050}, "later payment")

	// 5. An order already invoiced keeps its invoice; nothing posts again.
	billed := ready()
	if _, err := invoices.Create(ctx, f.ws.ID, billed, today, today); err != nil {
		t.Fatal(err)
	}
	books = moved(books, sale, "invoiced before the handoff")
	if _, err := flow.Transition(ctx, f.ws.ID, billed, handOver(billed, "collect-1")); err != nil {
		t.Fatal(err)
	}
	books = moved(books, nil, "handoff of an invoiced order")

	// 6. Two handoffs at once post one sale.
	raced := ready()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = flow.Transition(ctx, f.ws.ID, raced, handOver(raced, "race-"+strconv.Itoa(i)))
		}(i)
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Errorf("racing handoffs: %v, %v; want exactly one", errs[0], errs[1])
	}
	moved(books, sale, "racing handoffs")

	// 7. An order has one invoice, and a voided one counts. If it was voided
	// before the handoff, the goods still go out, nothing posts, and the
	// pickup check lists the order. One voided after the handoff was in the
	// books and taken out on purpose, so it is not listed.
	voided := ready()
	inv, err := invoices.Create(ctx, f.ws.ID, voided, today, today)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{inv.ID, f.count(t, `SELECT id FROM invoices WHERE order_id = $1`, raced)} {
		if err := invoices.SetStatus(ctx, f.ws.ID, id, domain.InvoiceStatusVoid, today); err != nil {
			t.Fatal(err)
		}
	}
	books = balances(f.ws.ID)
	if _, err := flow.Transition(ctx, f.ws.ID, voided, handOver(voided, "collect-1")); err != nil {
		t.Fatal(err)
	}
	books = moved(books, nil, "handoff after a voided invoice")
	found, _, err := flow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].OrderID != voided || found[0].Kind != DiscrepancyUnpaidNotInvoiced || found[0].Detail != "void" || found[0].Amount != 10.5 {
		t.Errorf("pickup check: %+v, want only order %d, unpaid and not invoiced", found, voided)
	}

	// 8. Books closed for the day: refused whole, the order stays ready.
	closed := ready()
	if err := NewBooksLock(f.repos).Close(ctx, f.ws.ID, actor.ID, day); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Transition(ctx, f.ws.ID, closed, handOver(closed, "collect-1")); !errors.Is(err, ErrPeriodClosed) {
		t.Errorf("handoff in a closed period: %v, want ErrPeriodClosed", err)
	}
	if n := f.count(t, `SELECT (SELECT COUNT(*) FROM invoices WHERE order_id = $1) + (SELECT COUNT(*) FROM pickup_workflows WHERE order_id = $1 AND stage <> 'ready')`, closed); n != 0 {
		t.Error("a refused handoff left an invoice or moved the order")
	}
	moved(books, nil, "closed books")
	if n := journals(f.other.ID); n != otherBooks {
		t.Errorf("the other business's books gained %d journals", n-otherBooks)
	}
}
