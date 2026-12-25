package success_test

// Activation times are read from each business's own records (#1671).
// Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/success"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A first paid sale counts at the counter and online, through the same code
// the app uses, without any recorded event.
func TestPaidSaleIsReadFromOrders(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	repos := repository.New(pool)
	orders := repository.NewOrderRepository(repos)
	invoices := repository.NewInvoiceRepository(repos)
	pickups := repository.NewPickupWorkflowRepository(repos)
	run := time.Now().UnixNano()
	today := time.Now().UTC().Truncate(24 * time.Hour)

	type shop struct {
		ws      domain.Workspace
		actor   domain.User
		product domain.Product
		slug    string
	}
	newShop := func(tag string) shop {
		t.Helper()
		accounts := repository.NewAccountRepository(repos)
		u, err := accounts.UpsertUser(ctx, fmt.Sprintf("activation-%s-%d@example.test", tag, run))
		must(t, err)
		ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Activation " + tag})
		must(t, err)
		_, err = pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID)
		must(t, err)
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "TEA", Name: "Tea",
			Price: 5, StockQuantity: 50, Status: domain.ProductStatusActive}, u)
		must(t, err)
		s := shop{ws: ws, actor: u, product: p, slug: fmt.Sprintf("act-%s-%d", tag, run%1_000_000_000)}
		must(t, repository.SaveStorefront(ctx, pool, ws.ID, repository.Storefront{WorkspaceID: ws.ID, Slug: s.slug,
			DisplayName: tag, PickupAddress: "1 Main St", Enabled: true}))
		must(t, repository.SaveOnlinePublishing(ctx, pool, ws.ID, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}))
		return s
	}
	counter := func(s shop) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: s.ws.ID, OrderDate: today, CreatedBy: s.actor, Status: domain.OrderStatusOpen, WalkIn: true,
			ClientToken: fmt.Sprintf("c-%d-%d", s.ws.ID, run), Items: []domain.OrderItem{{ProductID: s.product.ID, Quantity: 1}}},
			[]domain.InvoicePayment{{Amount: 5, Method: domain.PayCash}}, s.actor.ID, today)
		must(t, err)
		return o
	}
	// online places a pickup order and walks it to the handoff.
	online := func(s shop, payFirst bool) int {
		t.Helper()
		o, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{WorkspaceID: s.ws.ID, Slug: s.slug, Name: "Ana", Email: "ana@example.test",
			Phone: "555-0100", Token: fmt.Sprintf("activation-token-%d-%d", s.ws.ID, run), ExpectedCents: 500, UnitPrices: []int64{500},
			Items: []domain.OrderItem{{ProductID: s.product.ID, Quantity: 1}}})
		must(t, err)
		step := func(version int, a repository.PickupAction) {
			t.Helper()
			a.Version, a.Actor, a.EventKey = version, s.actor, fmt.Sprintf("activation-event-%d-%d-%d", o.ID, version, run)
			_, err := pickups.Transition(ctx, s.ws.ID, o.ID, a)
			must(t, err)
		}
		step(0, repository.PickupAction{Action: "accept", EstimateMinutes: 10})
		step(1, repository.PickupAction{Action: "prepare"})
		step(2, repository.PickupAction{Action: "ready"})
		collect := repository.PickupAction{Action: "collect", AllowUnpaid: true, Reason: "Pays later"}
		if payFirst {
			collect = repository.PickupAction{Action: "collect", Payment: &repository.PickupPayment{Method: domain.PayCash, ExpectedCents: 500, Day: today}}
		}
		step(3, collect)
		return o.ID
	}
	get := func(s shop) success.Customer {
		t.Helper()
		list, _, err := success.Load(ctx, pool, time.Now())
		must(t, err)
		for _, c := range list {
			if c.WorkspaceID == int64(s.ws.ID) {
				return c
			}
		}
		t.Fatalf("workspace %d not loaded", s.ws.ID)
		return success.Customer{}
	}
	stamp := func(sql string, args ...any) (at time.Time) {
		t.Helper()
		must(t, pool.QueryRow(ctx, sql, args...).Scan(&at))
		return at
	}
	same := func(tag string, got *time.Time, want time.Time) {
		t.Helper()
		if got == nil || !got.Equal(want) {
			t.Errorf("%s: first paid sale %v, want %v", tag, got, want)
		}
	}

	atCounter := newShop("counter")
	sale := counter(atCounter)
	same("counter", get(atCounter).FirstPaidSaleAt, stamp(`SELECT created_at FROM orders WHERE id = $1`, sale.ID))

	paidOnline := newShop("online")
	id := online(paidOnline, true)
	c := get(paidOnline)
	same("online", c.FirstPaidSaleAt, stamp(`SELECT collected_at FROM pickup_workflows WHERE order_id = $1`, id))
	if c.Stage != success.FirstSale {
		t.Errorf("online sale: stage %v", c.Stage)
	}

	// Handed over unpaid is not a paid sale until the money arrives.
	later := newShop("later")
	id = online(later, false)
	if c := get(later); c.HasPaidSale() {
		t.Errorf("unpaid handoff counted as a paid sale: %+v", c.Signals)
	}
	var invoice int
	must(t, pool.QueryRow(ctx, `SELECT id FROM invoices WHERE order_id = $1`, id).Scan(&invoice))
	_, err := invoices.AddPayment(ctx, later.ws.ID, invoice, domain.InvoicePayment{PaidOn: today, Amount: 5, Method: domain.PayCash}, later.actor.ID)
	must(t, err)
	same("paid after handoff", get(later).FirstPaidSaleAt, stamp(`SELECT created_at FROM invoice_payments WHERE invoice_id = $1`, invoice))
	// One business's sales never show on another.
	if c := get(newShop("bystander")); c.HasPaidSale() {
		t.Errorf("another business's sale: %+v", c.Signals)
	}

	// A customer merge rewrites updated_at; the sale's time stays.
	_, err = pool.Exec(ctx, `UPDATE orders SET updated_at = now() + interval '1 day' WHERE id = $1`, sale.ID)
	must(t, err)
	same("after a later edit", get(atCounter).FirstPaidSaleAt, stamp(`SELECT created_at FROM orders WHERE id = $1`, sale.ID))

	// All given back: no sale left.
	full, err := orders.Get(ctx, atCounter.ws.ID, sale.ID)
	must(t, err)
	r := domain.SaleReversal{Token: "activation-refund", Kind: domain.SaleRefund, Date: today, Reason: "Returned", Quote: true,
		Items: map[int]domain.ReturnItem{full.Items[0].ID: {Quantity: 1, Restock: true}}}
	q, err := orders.ReverseSale(ctx, atCounter.ws.ID, sale.ID, atCounter.actor, r)
	must(t, err)
	r.Quote, r.Confirmation = false, q.Confirmation
	_, err = orders.ReverseSale(ctx, atCounter.ws.ID, sale.ID, atCounter.actor, r)
	must(t, err)
	if c := get(atCounter); c.HasPaidSale() {
		t.Errorf("a fully refunded sale still counts: %+v", c.Signals)
	}
}

// Durations, "not yet", "not recorded" and the weekly summary, against
// fixtures in 2001 so no other test's businesses fall in the weeks. The
// transaction is rolled back.
func TestActivationTimesAndWeeks(t *testing.T) {
	trackFrom(t, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	pool := testPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	now := time.Date(2001, 3, 14, 12, 0, 0, 0, time.UTC) // a Wednesday
	monday := time.Date(2001, 3, 12, 9, 0, 0, 0, time.UTC)

	insert := func(sql string, args ...any) (id int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, sql, args...).Scan(&id); err != nil && err != pgx.ErrNoRows {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	n := 0
	business := func(created time.Time) int64 {
		n++
		return insert(`INSERT INTO workspaces (name, created_at) VALUES ($1, $2) RETURNING id`, fmt.Sprintf("Week %d", n), created)
	}
	product := func(ws int64, at time.Time, published bool) {
		insert(`INSERT INTO products (workspace_id, sku, name, price, online_price, status, online_published, online_pickup, created_at)
			VALUES ($1, 'P', 'P', 5, 5, 'active', $3, $3, $2) RETURNING id`, ws, at, published)
	}
	wentOnline := func(ws int64, at time.Time) {
		insert(`INSERT INTO growth_conversion_events (workspace_id, event_type, occurred_at) VALUES ($1, 'went_online', $2) RETURNING workspace_id`, ws, at)
	}
	// sale is a counter order rung up and paid at at.
	sale := func(ws int64, number int, at time.Time, status string, note string) {
		customer := insert(`INSERT INTO customers (workspace_id, first_name, email, status, price_level)
			VALUES ($1, 'C', $2, 'active', 'retail') RETURNING id`, ws, fmt.Sprintf("c%d-%d@example.test", ws, number))
		order := insert(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, created_at, updated_at)
			VALUES ($1, $2, $3, $4::timestamptz::date, $5, 5, $4, $4) RETURNING id`, ws, number, customer, at, status)
		invoice := insert(`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
			VALUES ($1, $2, $3, $4::timestamptz::date, $4::timestamptz::date, 5, 'unpaid') RETURNING id`, ws, number, order, at)
		insert(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method, note, created_at)
			VALUES ($1, $2, $3::timestamptz::date, 5, 'cash', $4, $3) RETURNING id`, ws, invoice, at, note)
	}

	// This week: everything in four minutes.
	quick := business(monday)
	product(quick, monday.Add(time.Minute), true)
	wentOnline(quick, monday.Add(2*time.Minute))
	sale(quick, 1, monday.Add(4*time.Minute), "fulfilled", "")
	// Slower, online with no record of when, a cancelled sale.
	slow := business(monday)
	product(slow, monday.Add(3*time.Minute), true)
	insert(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1, 'weeks-slow-2001', 'S', true) RETURNING workspace_id`, slow)
	sale(slow, 1, monday.Add(time.Minute), "cancelled", "")
	sale(slow, 2, monday.Add(2*time.Hour+10*time.Minute), "fulfilled", "")
	// Nothing yet.
	idle := business(monday)
	// A sale copied from before payments had times.
	legacy := business(monday.AddDate(0, 0, -7))
	sale(legacy, 1, monday.AddDate(0, 0, -6), "fulfilled", "Recorded before part payments")
	// Not registrations: unclaimed, and prepared then claimed.
	insert(`INSERT INTO workspaces (name, unclaimed, created_at) VALUES ('Unclaimed', true, $1) RETURNING id`, monday)
	claimed := business(monday)
	insert(`INSERT INTO ownership_claims (workspace_id, email, token_hash, created_by_admin_email, expires_at, accepted_at)
		VALUES ($1, 'o@example.test', sha256(convert_to($2, 'utf8')), 'a@example.test', now(), now()) RETURNING id`, claimed, fmt.Sprint("t", claimed))
	// Older than twelve weeks.
	business(monday.AddDate(0, 0, -7*success.Weeks))

	// LoadAll: newer businesses than 2001's fill the page Load reads.
	list, err := success.LoadAll(ctx, tx, now)
	must(t, err)
	times := map[int64]string{}
	for _, c := range list {
		p, o, s := c.Times()
		times[c.WorkspaceID] = p + " | " + o + " | " + s
		if c.WorkspaceID == claimed && !c.StaffPrepared {
			t.Error("claimed prepared business not marked")
		}
	}
	want := map[int64]string{
		quick:  "1 min | 2 min | 4 min",
		slow:   "3 min | not recorded | 2 h 10 min",
		idle:   "not yet | not yet | not yet",
		legacy: "not yet | not yet | not recorded",
	}
	for id, w := range want {
		if got, ok := times[id]; ok && got != w {
			t.Errorf("workspace %d: %q, want %q", id, got, w)
		} else if !ok {
			t.Errorf("workspace %d not loaded", id)
		}
	}

	weeks, err := success.Weekly(ctx, tx, now)
	must(t, err)
	if len(weeks) != 2 {
		t.Fatalf("weeks: %+v", weeks)
	}
	got, older := weeks[0], weeks[1]
	wantWeek := success.Week{Start: got.Start, Registered: 3, WithinTarget: 1,
		Product:  success.Step{Reached: 2, Timed: 2, Median: 2 * time.Minute},
		Online:   success.Step{Reached: 2, Timed: 1, Median: 2 * time.Minute},
		PaidSale: success.Step{Reached: 2, Timed: 2, Median: (4*time.Minute + 130*time.Minute) / 2}}
	if got != wantWeek || got.Start.Format(time.DateOnly) != "2001-03-12" {
		t.Errorf("this week: %+v, want %+v", got, wantWeek)
	}
	if older.Registered != 1 || older.PaidSale.Reached != 1 || older.PaidSale.Timed != 0 || older.WithinTarget != 0 {
		t.Errorf("week before: %+v", older)
	}
}

func TestTook(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second: "under 1 min", 4 * time.Minute: "4 min", 2 * time.Hour: "2 h",
		130 * time.Minute: "2 h 10 min", 72 * time.Hour: "3 days",
	} {
		if got := success.Took(d); got != want {
			t.Errorf("Took(%v) = %q, want %q", d, got, want)
		}
	}
}
