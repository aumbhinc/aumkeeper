package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The pickup transition contract (#524) against Postgres: allowed and
// forbidden moves, stale versions, replays, accept racing decline, two
// handoffs racing, the settled-balance rule with an explicit unpaid
// exception, task sync, history, cross-store IDs, and rollback when a
// write fails part way.
func TestPickupTransitionContract(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	email := "transitions-" + suffix + "@example.test"
	ws := newWorkspace(t, ctx, pool, email)
	other := newWorkspace(t, ctx, pool, "transitions-other-"+suffix+"@example.test")
	var actor domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&actor.ID, &actor.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "flow-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Flow", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 40, 'active', true, true, 5) RETURNING id`, ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	orders := 0
	place := func() int {
		t.Helper()
		orders++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("transition-token-%s-%03d", suffix, orders), ExpectedCents: 1000, UnitPrices: []int64{500},
			Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	one := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	stock := func() string { return one(`SELECT stock_quantity::text FROM products WHERE id = $1`, tea) }
	stage := func(id int) string {
		return one(`SELECT stage || ' v' || version FROM pickup_workflows WHERE order_id = $1`, id)
	}
	task := func(id int) string { return one(`SELECT status FROM tasks WHERE pickup_order_id = $1`, id) }
	repo := NewPickupWorkflowRepository(New(pool))
	keys := 0
	key := func() string { keys++; return fmt.Sprintf("event-%s-%04d", suffix, keys) }
	act := func(id int, a PickupAction) (PickupResult, error) {
		a.Actor = actor
		return repo.Transition(ctx, ws.ID, id, a)
	}
	must := func(id int, a PickupAction) PickupResult {
		t.Helper()
		r, err := act(id, a)
		if err != nil {
			t.Fatalf("order %d %s: %v", id, a.Action, err)
		}
		return r
	}
	refused := func(id int, a PickupAction, want error) {
		t.Helper()
		before := stage(id)
		if _, err := act(id, a); !errors.Is(err, want) {
			t.Errorf("order %d %s v%d: %v, want %v", id, a.Action, a.Version, err, want)
		}
		if after := stage(id); after != before {
			t.Errorf("order %d: refused %s changed %s to %s", id, a.Action, before, after)
		}
	}

	// Submitted means awaiting review: nothing but accept or decline.
	first := place()
	if stage(first) != "new v0" || stock() != "38" {
		t.Fatalf("placed: %s, stock %s", stage(first), stock())
	}
	for _, action := range []string{"prepare", "ready", "collect"} {
		refused(first, PickupAction{Action: action, Version: 0, EventKey: key()}, ErrStatusChange)
	}
	refused(first, PickupAction{Action: "accept", Version: 0, EventKey: key()}, ErrPickupReason) // no estimate
	refused(first, PickupAction{Action: "decline", Version: 0, EventKey: key()}, ErrPickupReason)
	refused(first, PickupAction{Action: "decline", Version: 0, EventKey: key(), Reason: strings.Repeat("x", 301)}, ErrPickupReason)
	if _, err := repo.Transition(ctx, other.ID, first, PickupAction{Action: "accept", Version: 0, EventKey: key(), EstimateMinutes: 10, Actor: actor}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another store's order: %v, want ErrNotFound", err)
	}

	// Accept, then a repeated submit returns the same result.
	accept := PickupAction{Action: "accept", Version: 0, EventKey: key(), EstimateMinutes: 25}
	if r := must(first, accept); r.Stage != "accepted" || r.Version != 1 || r.Replayed {
		t.Fatalf("accept: %+v", r)
	}
	if r := must(first, accept); !r.Replayed || r.Stage != "accepted" || stage(first) != "accepted v1" {
		t.Fatalf("replayed accept: %+v, %s", r, stage(first))
	}
	refused(first, PickupAction{Action: "prepare", Version: 0, EventKey: key()}, ErrStatusChange) // stale page
	must(first, PickupAction{Action: "prepare", Version: 1, EventKey: key()})
	if task(first) != domain.TaskInProgress {
		t.Errorf("preparing should start the pickup task: %s", task(first))
	}
	must(first, PickupAction{Action: "ready", Version: 2, EventKey: key()})

	// Collecting needs a settled balance, or an explicit unpaid handoff.
	refused(first, PickupAction{Action: "collect", Version: 3, EventKey: key()}, ErrPickupUnpaid)
	refused(first, PickupAction{Action: "collect", Version: 3, EventKey: key(), AllowUnpaid: true}, ErrPickupReason)

	// Two handoffs at once: one commits, the other is told to refresh.
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = act(first, PickupAction{Action: "collect", Version: 3, EventKey: key2(suffix, i), AllowUnpaid: true, Reason: "Pays on account"})
		}(i)
	}
	wg.Wait()
	if (results[0] == nil) == (results[1] == nil) || !(errors.Is(results[0], ErrStatusChange) || errors.Is(results[1], ErrStatusChange)) {
		t.Errorf("racing handoffs: %v, %v; want exactly one", results[0], results[1])
	}
	if stage(first) != "collected v4" || task(first) != domain.TaskDone ||
		one(`SELECT status FROM orders WHERE id = $1`, first) != domain.OrderStatusFulfilled ||
		one(`SELECT unpaid_handoff_cents::text || ' ' || unpaid_reason FROM pickup_workflows WHERE order_id = $1`, first) != "1000 Pays on account" {
		t.Errorf("after handoff: %s, task %s", stage(first), task(first))
	}
	if n := one(`SELECT count(*)::text FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id WHERE i.order_id = $1`, first); n != "0" {
		t.Error("a handoff must never record a payment")
	}
	history, err := repo.PickupHistory(ctx, ws.ID, first)
	if err != nil || len(history) != 4 || history[0].Action != "accept" || history[0].From != "new" || history[3].To != "collected" ||
		history[3].UnpaidCents == nil || *history[3].UnpaidCents != 1000 || history[3].Actor != actor.Email {
		t.Fatalf("history: %+v, %v", history, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pickup_events SET reason = 'edited' WHERE order_id = $1`, first); err == nil {
		t.Error("pickup history must be append-only")
	}

	// A paid order collects with no exception recorded.
	paid := place()
	must(paid, PickupAction{Action: "accept", Version: 0, EventKey: key(), EstimateMinutes: 10})
	must(paid, PickupAction{Action: "prepare", Version: 1, EventKey: key()})
	must(paid, PickupAction{Action: "ready", Version: 2, EventKey: key()})
	// Settle it through the real invoice and payment path, so the invoice
	// row is paid the way production pays it: a payment row, amount_paid
	// equal to the amount, and paid_on set.
	invoices := NewInvoiceRepository(New(pool))
	today := time.Now().UTC().Truncate(24 * time.Hour)
	inv, err := invoices.Create(ctx, ws.ID, paid, today, today)
	if err != nil {
		t.Fatal(err)
	}
	// Part paid is still owed: the handoff is refused.
	if _, err := invoices.AddPayment(ctx, ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 4, Method: domain.PayCard}, actor.ID); err != nil {
		t.Fatal(err)
	}
	refused(paid, PickupAction{Action: "collect", Version: 3, EventKey: key()}, ErrPickupUnpaid)
	if _, err := invoices.AddPayment(ctx, ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 6, Method: domain.PayCard}, actor.ID); err != nil {
		t.Fatal(err)
	}
	collect := PickupAction{Action: "collect", Version: 3, EventKey: key()}
	must(paid, collect)
	if one(`SELECT COALESCE(unpaid_handoff_cents::text, 'none') FROM pickup_workflows WHERE order_id = $1`, paid) != "none" {
		t.Error("a paid handoff should record no unpaid balance")
	}
	// A replayed handoff changes nothing and adds no invoice or payment.
	if r := must(paid, collect); !r.Replayed || r.Stage != "collected" || stage(paid) != "collected v4" {
		t.Errorf("replayed handoff: %+v, %s", r, stage(paid))
	}
	if got := one(`SELECT count(DISTINCT i.id)::text || ' ' || count(p.id)::text || ' ' || min(i.status) || ' ' || min(i.amount_paid)::text
		FROM invoices i LEFT JOIN invoice_payments p ON p.invoice_id = i.id WHERE i.order_id = $1`, paid); got != "1 2 paid 10.00" {
		t.Errorf("paid handoff invoice and payments: %s, want 1 invoice, 2 payments, paid 10.00", got)
	}

	// Accept racing decline: one wins. A decline puts the stock back once.
	raced := place()
	before := stock()
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = act(raced, PickupAction{Action: "accept", Version: 0, EventKey: key2(suffix, 10), EstimateMinutes: 15})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = act(raced, PickupAction{Action: "decline", Version: 0, EventKey: key2(suffix, 11), Reason: "Out of tea"})
	}()
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("accept vs decline: %v, %v; want exactly one", errs[0], errs[1])
	}
	if errs[1] == nil {
		n, _ := strconv.Atoi(before)
		if stock() != strconv.Itoa(n+2) || task(raced) != domain.TaskCancelled || one(`SELECT status FROM orders WHERE id = $1`, raced) != domain.OrderStatusCancelled {
			t.Errorf("decline won: stock %s (was %s), task %s", stock(), before, task(raced))
		}
	} else if stock() != before {
		t.Errorf("accept won but stock moved: %s, was %s", stock(), before)
	}
	// Whichever won, the order ends declined with its stock back exactly
	// once: if accept won, declining the accepted order (v1) is allowed and
	// restocks; then a further decline (a new key) is refused and moves no
	// stock.
	n, _ := strconv.Atoi(before)
	if errs[0] == nil {
		if r := must(raced, PickupAction{Action: "decline", Version: 1, EventKey: key(), Reason: "Out of tea"}); r.Stage != "declined" || r.Version != 2 {
			t.Errorf("decline after accept: %+v", r)
		}
	}
	declined := stage(raced)
	if !strings.HasPrefix(declined, "declined v") || stock() != strconv.Itoa(n+2) || task(raced) != domain.TaskCancelled ||
		one(`SELECT status FROM orders WHERE id = $1`, raced) != domain.OrderStatusCancelled {
		t.Errorf("after decline: %s, stock %s (was %s), task %s", declined, stock(), before, task(raced))
	}
	v, _ := strconv.Atoi(strings.TrimPrefix(declined, "declined v"))
	for _, version := range []int{v - 1, v} {
		refused(raced, PickupAction{Action: "decline", Version: version, EventKey: key(), Reason: "Again"}, ErrStatusChange)
	}
	if stock() != strconv.Itoa(n+2) {
		t.Errorf("second decline moved stock: %s, want %d", stock(), n+2)
	}

	// One event ID per row: a key spent on accept and then sent with
	// decline (the Back button) is refused, never reported as done, and
	// the order stays accepted with its stock held.
	reuse := place()
	before = stock()
	spent := PickupAction{Action: "accept", Version: 0, EventKey: key(), EstimateMinutes: 20}
	must(reuse, spent)
	if _, err := act(reuse, PickupAction{Action: "decline", Version: 0, EventKey: spent.EventKey, Reason: "Out of stock"}); !errors.Is(err, ErrPickupKeyReused) {
		t.Errorf("decline with the accept's key: %v, want ErrPickupKeyReused", err)
	}
	if stage(reuse) != "accepted v1" || stock() != before || task(reuse) != domain.TaskTodo ||
		one(`SELECT status || ' ' || (SELECT count(*) FROM pickup_events WHERE order_id = $1)::text FROM orders WHERE id = $1`, reuse) != domain.OrderStatusOpen+" 1" {
		t.Errorf("reused key changed the order: %s, stock %s (was %s), task %s", stage(reuse), stock(), before, task(reuse))
	}
	if r := must(reuse, spent); !r.Replayed || r.Stage != "accepted" {
		t.Errorf("true replay after a refused reuse: %+v", r)
	}

	// A write that fails part way rolls everything back: the event key
	// below is already used in this business, so recording the step fails
	// after the decline has restocked and cancelled in the same transaction.
	broken := place()
	before = stock()
	if _, err := act(broken, PickupAction{Action: "decline", Version: 0, EventKey: accept.EventKey, Reason: "Out of tea"}); err == nil {
		t.Fatal("a decline whose history write fails should fail")
	}
	if stage(broken) != "new v0" || stock() != before || task(broken) != domain.TaskTodo ||
		one(`SELECT status FROM orders WHERE id = $1`, broken) != domain.OrderStatusOpen {
		t.Errorf("failed decline left changes: %s, stock %s (was %s), task %s", stage(broken), stock(), before, task(broken))
	}
}

func key2(suffix string, n int) string { return fmt.Sprintf("race-%s-%04d", suffix, n) }
