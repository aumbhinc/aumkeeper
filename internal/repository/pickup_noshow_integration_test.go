package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// No-show and cancellation with payment reversal (#530): a no-show waits
// for the grace period after "ready", stock returns once, a handed-over
// order is refused, another business's order is not found, and an invoiced
// order is cancelled only when payments are reversed, with balanced books.
func TestPickupNoShowAndPaidCancellation(t *testing.T) {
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
	email := "noshow-" + suffix + "@example.test"
	ws := newWorkspace(t, ctx, pool, email)
	other := newWorkspace(t, ctx, pool, "noshow-other-"+suffix+"@example.test")
	var actor domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&actor.ID, &actor.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "noshow-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "NoShow", PickupAddress: "1 Main St", Enabled: true}); err != nil {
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
			Token: fmt.Sprintf("noshow-guest-pickup-token-%s-%03d", suffix, orders), ExpectedCents: 1000, UnitPrices: []int64{500},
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
	repo := NewPickupWorkflowRepository(New(pool))
	keys := 0
	key := func() string { keys++; return fmt.Sprintf("noshow-event-%s-%04d", suffix, keys) }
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
	ready := func(id int) {
		t.Helper()
		must(id, PickupAction{Action: "accept", Version: 0, EventKey: key(), EstimateMinutes: 10})
		must(id, PickupAction{Action: "prepare", Version: 1, EventKey: key()})
		must(id, PickupAction{Action: "ready", Version: 2, EventKey: key()})
	}
	late := time.Now().Add(3 * time.Hour) // past the default 120-minute grace
	checkBalanced := func(when string) {
		t.Helper()
		if n := one(`SELECT COUNT(*)::text FROM (
			SELECT j.id FROM accounting_journals j
			LEFT JOIN accounting_lines l ON l.journal_id = j.id AND l.workspace_id = j.workspace_id
			WHERE j.workspace_id = $1 AND j.posted
			GROUP BY j.id HAVING COALESCE(SUM(l.debit_cents), 0) <> COALESCE(SUM(l.credit_cents), 0) OR COUNT(l.id) = 0
		) bad`, ws.ID); n != "0" {
			t.Fatalf("%s: %s journals do not balance", when, n)
		}
	}

	// Before the grace period ends, and from any stage but ready, a no-show
	// is refused and nothing changes.
	early := place()
	if _, err := act(early, PickupAction{Action: "decline", NoShow: true, Version: 0, EventKey: key()}); !errors.Is(err, ErrPickupNoShowEarly) {
		t.Errorf("no-show of a new order: %v", err)
	}
	ready(early)
	if _, err := act(early, PickupAction{Action: "decline", NoShow: true, Version: 3, EventKey: key()}); !errors.Is(err, ErrPickupNoShowEarly) {
		t.Errorf("no-show inside the grace period: %v", err)
	}
	if stage(early) != "ready v3" || stock() != "38" {
		t.Fatalf("refused no-shows changed things: %s, stock %s", stage(early), stock())
	}
	// Another business cannot act on this order, grace or not.
	if _, err := repo.Transition(ctx, other.ID, early, PickupAction{Action: "decline", NoShow: true, Version: 3, EventKey: key(), Now: late, Actor: actor}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business's no-show: %v", err)
	}
	// After the grace period: one no-show, stock back once, however often it is submitted.
	k := key()
	first := must(early, PickupAction{Action: "decline", NoShow: true, Version: 3, EventKey: k, Now: late})
	if first.Stage != "declined" || first.Replayed || stock() != "40" {
		t.Fatalf("no-show: %+v, stock %s", first, stock())
	}
	if again := must(early, PickupAction{Action: "decline", NoShow: true, Version: 3, EventKey: k, Now: late}); !again.Replayed || stock() != "40" {
		t.Errorf("repeated no-show: %+v, stock %s", again, stock())
	}
	if _, err := act(early, PickupAction{Action: "decline", NoShow: true, Version: 4, EventKey: key(), Now: late}); !errors.Is(err, ErrStatusChange) || stock() != "40" {
		t.Errorf("second no-show with a new key: %v, stock %s", err, stock())
	}
	if one(`SELECT status FROM orders WHERE id = $1`, early) != domain.OrderStatusCancelled ||
		one(`SELECT reason FROM pickup_events WHERE order_id = $1 AND action = 'decline'`, early) != "No-show: Not collected" {
		t.Error("no-show should cancel the order and record the reason")
	}
	if one(`SELECT COUNT(*)::text FROM pickup_notifications WHERE order_id = $1 AND event = $2`, early, PickupEventCancelled) != "1" {
		t.Error("the customer should get one cancellation email")
	}

	// A handed-over order cannot be cancelled or marked no-show.
	handed := place()
	ready(handed)
	must(handed, PickupAction{Action: "collect", Version: 3, EventKey: key(), AllowUnpaid: true, Reason: "Pays on account"})
	before := stock()
	for _, noShow := range []bool{true, false} {
		if _, err := act(handed, PickupAction{Action: "decline", NoShow: noShow, Version: 4, EventKey: key(), Reason: "Changed mind", Now: late, ReversePayments: true}); !errors.Is(err, ErrStatusChange) {
			t.Errorf("handed-over order (no-show %v): %v", noShow, err)
		}
	}
	if stock() != before || one(`SELECT status FROM orders WHERE id = $1`, handed) != domain.OrderStatusFulfilled {
		t.Error("a refused cancellation changed a handed-over order")
	}

	// A paid order: refused without reversal, cancelled with it, books balanced.
	paid := place()
	ready(paid)
	invoices := NewInvoiceRepository(New(pool))
	today := time.Now().UTC().Truncate(24 * time.Hour)
	inv, err := invoices.Create(ctx, ws.ID, paid, today, today.AddDate(0, 0, 7))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoices.AddPayment(ctx, ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 10, Method: domain.PayCash}, actor.ID); err != nil {
		t.Fatal(err)
	}
	checkBalanced("paid order")
	before = stock()
	if _, err := act(paid, PickupAction{Action: "decline", NoShow: true, Version: 3, EventKey: key(), Now: late}); !errors.Is(err, ErrOrderInvoiced) {
		t.Errorf("paid no-show without reversal: %v", err)
	}
	if stock() != before || stage(paid) != "ready v3" {
		t.Fatalf("refused paid no-show changed things: %s, stock %s", stage(paid), stock())
	}
	// Still inside the grace period: reversal does not skip it.
	if _, err := act(paid, PickupAction{Action: "decline", NoShow: true, ReversePayments: true, Version: 3, EventKey: key()}); !errors.Is(err, ErrPickupNoShowEarly) {
		t.Errorf("paid no-show inside grace: %v", err)
	}
	// Another business cannot reverse these payments.
	if _, err := repo.Transition(ctx, other.ID, paid, PickupAction{Action: "decline", NoShow: true, ReversePayments: true, Version: 3, EventKey: key(), Now: late, Actor: actor}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business's paid no-show: %v", err)
	}
	k = key()
	res := must(paid, PickupAction{Action: "decline", NoShow: true, ReversePayments: true, Version: 3, EventKey: k, Now: late, BusinessDay: today})
	if res.Stage != "declined" || stock() != strconv.Itoa(atoi(before)+2) {
		t.Fatalf("paid no-show: %+v, stock %s (was %s)", res, stock(), before)
	}
	if again := must(paid, PickupAction{Action: "decline", NoShow: true, ReversePayments: true, Version: 3, EventKey: k, Now: late, BusinessDay: today}); !again.Replayed {
		t.Errorf("repeated paid no-show: %+v", again)
	}
	if one(`SELECT status || ' ' || amount_paid::text FROM invoices WHERE id = $1`, inv.ID) != "void 0.00" ||
		one(`SELECT COUNT(*)::text FROM invoice_payments WHERE invoice_id = $1`, inv.ID) != "0" {
		t.Error("the invoice should be void with no payments left")
	}
	checkBalanced("after paid no-show")
	// Every account nets to zero: the sale, its payment and its cost are all
	// reversed. The order handed over unpaid above still stands in the books
	// as a sale the customer owes for (#1108), so its invoice is left out.
	if n := one(`SELECT COUNT(*)::text FROM (
		SELECT l.account_id FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id
		WHERE j.workspace_id = $1 AND j.posted
		  AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = $2 AND j.source_key IN ('invoice-issue:' || i.id, 'invoice-cost:' || i.id))
		GROUP BY l.account_id HAVING SUM(l.debit_cents - l.credit_cents) <> 0) x`, ws.ID, handed); n != "0" {
		t.Errorf("%s accounts do not net to zero after the reversal", n)
	}

	// Cancelling (not a no-show) a paid order also needs the explicit reversal.
	cancel := place()
	if _, err := invoices.Create(ctx, ws.ID, cancel, today, today.AddDate(0, 0, 7)); err != nil {
		t.Fatal(err)
	}
	if _, err := act(cancel, PickupAction{Action: "decline", Version: 0, EventKey: key(), Reason: "Out of stock"}); !errors.Is(err, ErrOrderInvoiced) {
		t.Errorf("invoiced cancel without reversal: %v", err)
	}
	must(cancel, PickupAction{Action: "decline", ReversePayments: true, Version: 0, EventKey: key(), Reason: "Out of stock", BusinessDay: today})
	checkBalanced("after invoiced cancellation")
}
