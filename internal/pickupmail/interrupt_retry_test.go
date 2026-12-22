package pickupmail

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// scriptedProvider is a fake mail provider. It counts every attempt and
// every accepted message per recipient, and answers each recipient with
// the error its rule gives (nil: accepted).
type scriptedProvider struct {
	mu       sync.Mutex
	rule     map[string]error
	attempts map[string]int
	accepted map[string]int
}

func newScriptedProvider() *scriptedProvider {
	return &scriptedProvider{rule: map[string]error{}, attempts: map[string]int{}, accepted: map[string]int{}}
}

func (p *scriptedProvider) Send(_ context.Context, m mail.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts[m.To]++
	if err := p.rule[m.To]; err != nil {
		return err
	}
	p.accepted[m.To]++
	return nil
}

func (p *scriptedProvider) counts(to string) (attempts, accepted int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts[to], p.accepted[to]
}

func (p *scriptedProvider) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, v := range p.accepted {
		n += v
	}
	return n
}

// cancelAtCommit begins real transactions whose Commit first cancels the
// request's context: the client went away (or the process is stopping)
// at the last moment, after every write of the checkout.
type cancelAtCommit struct {
	pool   *pgxpool.Pool
	cancel context.CancelFunc
}

func (c cancelAtCommit) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &cancelTx{Tx: tx, cancel: c.cancel}, nil
}

type cancelTx struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (t *cancelTx) Commit(ctx context.Context) error {
	t.cancel()
	return t.Tx.Commit(ctx)
}

// TestInterruptedSaleAndMailRetry (#548) interrupts a counter sale, an
// online pickup checkout and the email worker at each point where a real
// crash or lost response can happen, on an isolated database with a fake
// mail provider, and checks that each sale and each email lands exactly
// once. A second business runs the same sales with no interruptions as the
// control; both end with the same orders, stock, ledger and outbox.
//
//  1. Before commit: the sale fails at the ledger step, at COMMIT itself,
//     or because its context is cancelled mid-transaction. Nothing is
//     kept: no order, stock movement, invoice, payment, journal, customer,
//     pickup task or queued email.
//  2. After commit, before the client hears back: the same submission
//     (same one-time form token) is retried, also several at once. One
//     order, one stock movement per product, one journal, one invoice
//     and payment, and one queued email per event.
//  3. After the provider accepted an email, the worker could not record
//     it (the write failed, then the worker was restarted). It is never
//     sent again automatically: the lease expires as failed/unconfirmed
//     for staff to check (docs/database-recovery.md). AumKeeper passes no
//     idempotency key to the provider, so not resending is the only safe
//     behaviour, and this pins it. An email never attempted is sent once
//     after the restart; a rejected one is never retried; a deferred one
//     stops after PickupMailMaxAttempts.
func TestInterruptedSaleAndMailRetry(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	// Its own database: the test installs triggers that break writes, so
	// it must never share tables with tests running in other packages.
	name := fmt.Sprintf("interrupt_%d", os.Getpid())
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	repos := repository.New(pool)
	orders := repository.NewOrderRepository(repos)
	accounts := repository.NewAccountRepository(repos)
	today := time.Now().UTC().Truncate(24 * time.Hour)

	type shop struct {
		ws         int
		owner      domain.User
		slug       string
		tea, cake  int
		guestEmail string
	}
	newShop := func(tag string) shop {
		t.Helper()
		owner, err := accounts.UpsertUser(ctx, "owner-"+tag+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		exec(fmt.Sprintf(`UPDATE users SET email_verified_at = NOW() WHERE id = %d`, owner.ID)) // store alerts need it (#1281)
		w, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: "Interrupt " + tag})
		if err != nil {
			t.Fatal(err)
		}
		exec(fmt.Sprintf(`UPDATE workspaces SET sales_tax_rate = 0 WHERE id = %d`, w.ID))
		s := shop{ws: w.ID, owner: owner, slug: "interrupt-" + tag, guestEmail: "guest-" + tag + "@example.test"}
		if err := repository.SaveStorefront(ctx, pool, w.ID, repository.Storefront{WorkspaceID: w.ID, Slug: s.slug, DisplayName: "Shop " + tag, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		for _, p := range []struct {
			sku   string
			price int
			id    *int
		}{{"TEA", 10, &s.tea}, {"CAKE", 6, &s.cake}} {
			if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price)
				VALUES ($1, $2, $2, $3, 4, 50, 'active', true, true, $3) RETURNING id`, w.ID, p.sku, p.price).Scan(p.id); err != nil {
				t.Fatal(err)
			}
		}
		return s
	}
	control, hit := newShop("control"), newShop("interrupted")

	// counterSale is the POS checkout: two teas and a cake, paid in cash.
	counterSale := func(c context.Context, s shop, token string) (domain.Order, error) {
		return orders.CreateSale(c, domain.Order{WorkspaceID: s.ws, OrderDate: today, CreatedBy: s.owner, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: token, Items: []domain.OrderItem{{ProductID: s.tea, Quantity: 2}, {ProductID: s.cake, Quantity: 1}}},
			[]domain.InvoicePayment{{Amount: 26, Method: domain.PayCash}}, s.owner.ID, today)
	}
	// pickup is the online checkout: one tea, paid at pickup.
	pickup := func(c context.Context, d interface {
		Begin(context.Context) (pgx.Tx, error)
	}, s shop, token string) (domain.Order, error) {
		return repository.CreateGuestPickup(c, d, repository.GuestPickup{
			WorkspaceID: s.ws, Slug: s.slug, Name: "Guest", Email: s.guestEmail, Phone: "555-0100",
			Token: token, ExpectedCents: 1000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: s.tea, Quantity: 1}},
		})
	}
	saleToken := func(s shop) string { return fmt.Sprintf("sale-%d-%s", s.ws, strings.Repeat("s", 24)) }
	pickupToken := func(s shop) string { return fmt.Sprintf("pick-%d-%s", s.ws, strings.Repeat("p", 32)) }

	type snapshot struct {
		orders, items, movements, stock, invoices, payments, journals, lines,
		customers, workflows, tasks, outbox int
	}
	snap := func(s shop) snapshot {
		t.Helper()
		var v snapshot
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM orders WHERE workspace_id = $1),
			(SELECT count(*) FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1),
			(SELECT count(*) FROM stock_movements WHERE workspace_id = $1),
			(SELECT COALESCE(sum(stock_quantity), 0) FROM products WHERE workspace_id = $1),
			(SELECT count(*) FROM invoices WHERE workspace_id = $1),
			(SELECT count(*) FROM invoice_payments WHERE workspace_id = $1),
			(SELECT count(*) FROM accounting_journals WHERE workspace_id = $1),
			(SELECT count(*) FROM accounting_lines WHERE workspace_id = $1),
			(SELECT count(*) FROM customers WHERE workspace_id = $1),
			(SELECT count(*) FROM pickup_workflows p JOIN orders o ON o.id = p.order_id WHERE o.workspace_id = $1),
			(SELECT count(*) FROM tasks WHERE workspace_id = $1 AND pickup_order_id IS NOT NULL),
			(SELECT count(*) FROM pickup_notifications WHERE workspace_id = $1)`, s.ws).Scan(
			&v.orders, &v.items, &v.movements, &v.stock, &v.invoices, &v.payments, &v.journals, &v.lines,
			&v.customers, &v.workflows, &v.tasks, &v.outbox); err != nil {
			t.Fatal(err)
		}
		return v
	}
	mailState := func(orderID int, event string) (status, reason string, attempts int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT status, reason, attempts FROM pickup_notifications WHERE order_id = $1 AND event = $2`,
			orderID, event).Scan(&status, &reason, &attempts); err != nil {
			t.Fatalf("order %d %s email: %v", orderID, event, err)
		}
		return
	}

	// Control: the same sales, nothing interrupted.
	provider := newScriptedProvider()
	if _, err := counterSale(ctx, control, saleToken(control)); err != nil {
		t.Fatalf("control sale: %v", err)
	}
	controlPick, err := pickup(ctx, pool, control, pickupToken(control))
	if err != nil {
		t.Fatalf("control pickup: %v", err)
	}
	DeliverNow(ctx, pool, provider, "https://app.test", control.ws, controlPick.ID, repository.PickupEventStoreReceived, "")
	DeliverNow(ctx, pool, provider, "https://app.test", control.ws, controlPick.ID, repository.PickupEventReceived, "")
	want := snap(control)
	if want.orders != 2 || want.journals != 1 || want.invoices != 1 || want.payments != 1 || want.outbox != 2 || want.stock != 100-4 {
		t.Fatalf("control run: %+v", want)
	}
	if provider.total() != 2 {
		t.Fatalf("control run sent %d emails, want 2", provider.total())
	}

	// 1. Interrupted before commit. Each way of failing keeps nothing.
	empty := snap(hit)
	interrupt := func(label, install, remove string, run func() error) {
		t.Helper()
		exec(install)
		err := run()
		exec(remove)
		if err == nil {
			t.Fatalf("%s: the interrupted sale succeeded", label)
		}
		if got := snap(hit); got != empty {
			t.Fatalf("%s (%v) left data behind: %+v, want %+v", label, err, got, empty)
		}
		var placed *repository.ErrAlreadyPlaced
		if errors.As(err, &placed) {
			t.Fatalf("%s: %v", label, err)
		}
	}
	exec(`CREATE FUNCTION interrupt_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'interrupted (%)', TG_NAME; END $$`)
	exec(`CREATE FUNCTION interrupt_stall() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(5); RETURN NEW; END $$`)
	// At the ledger step: after the order, its stock movements, invoice
	// and payment were written.
	interrupt("sale failing at the journal",
		`CREATE TRIGGER interrupt_journal BEFORE INSERT ON accounting_journals FOR EACH ROW EXECUTE FUNCTION interrupt_fail()`,
		`DROP TRIGGER interrupt_journal ON accounting_journals`,
		func() error { _, err := counterSale(ctx, hit, saleToken(hit)); return err })
	// At COMMIT itself: a deferred check fails after every write.
	interrupt("sale failing at commit",
		`CREATE CONSTRAINT TRIGGER interrupt_commit AFTER INSERT ON stock_movements DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION interrupt_fail()`,
		`DROP TRIGGER interrupt_commit ON stock_movements`,
		func() error { _, err := counterSale(ctx, hit, saleToken(hit)); return err })
	// The request's context is cancelled while the journal is written.
	interrupt("sale cancelled mid-transaction",
		`CREATE TRIGGER interrupt_stall BEFORE INSERT ON accounting_journals FOR EACH ROW EXECUTE FUNCTION interrupt_stall()`,
		`DROP TRIGGER interrupt_stall ON accounting_journals`,
		func() error {
			c, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			_, err := counterSale(c, hit, saleToken(hit))
			return err
		})
	// The online checkout fails while queuing its emails, after the order,
	// stock movement, customer and pickup record were written.
	interrupt("pickup failing at the outbox",
		`CREATE TRIGGER interrupt_outbox BEFORE INSERT ON pickup_notifications FOR EACH ROW EXECUTE FUNCTION interrupt_fail()`,
		`DROP TRIGGER interrupt_outbox ON pickup_notifications`,
		func() error { _, err := pickup(ctx, pool, hit, pickupToken(hit)); return err })
	// The online checkout's context is cancelled just as it commits.
	interrupt("pickup cancelled at commit", `SELECT 1`, `SELECT 1`, func() error {
		c, cancel := context.WithCancel(ctx)
		defer cancel()
		_, err := pickup(c, cancelAtCommit{pool: pool, cancel: cancel}, hit, pickupToken(hit))
		return err
	})
	exec(`DROP FUNCTION interrupt_fail(); DROP FUNCTION interrupt_stall()`)

	// 2. Committed, and the client never heard back: the same form is
	// submitted again, first several times at once (double taps), then
	// once more later. Exactly one of them places the sale.
	submitTwice := func(label string, submit func() (domain.Order, error)) domain.Order {
		t.Helper()
		const n = 4
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			placed []domain.Order
			dupIDs []int
			others []error
		)
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				o, err := submit()
				var dup *repository.ErrAlreadyPlaced
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					placed = append(placed, o)
				case errors.As(err, &dup):
					dupIDs = append(dupIDs, dup.ID)
				default:
					others = append(others, err)
				}
			}()
		}
		wg.Wait()
		if len(placed) != 1 || len(dupIDs) != n-1 || len(others) != 0 {
			t.Fatalf("%s: %d placed, %d repeats, errors %v; want 1 placed and %d repeats", label, len(placed), len(dupIDs), others, n-1)
		}
		for _, id := range dupIDs {
			if id != placed[0].ID {
				t.Fatalf("%s: a repeat pointed to order %d, not %d", label, id, placed[0].ID)
			}
		}
		// The response was lost; the client tries again later.
		var dup *repository.ErrAlreadyPlaced
		if _, err := submit(); !errors.As(err, &dup) || dup.ID != placed[0].ID {
			t.Fatalf("%s: later retry: %v", label, err)
		}
		return placed[0]
	}
	submitTwice("counter sale", func() (domain.Order, error) { return counterSale(ctx, hit, saleToken(hit)) })
	hitPick := submitTwice("pickup checkout", func() (domain.Order, error) { return pickup(ctx, pool, hit, pickupToken(hit)) })

	// 3. The checkout request sends the confirmation; the provider accepts
	// it, but recording that fails, and the process dies before it gets
	// to the store alert.
	exec(`CREATE FUNCTION interrupt_lost_mark() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'interrupted: mark sent lost'; END $$`)
	exec(`CREATE TRIGGER interrupt_mark BEFORE UPDATE ON pickup_notifications FOR EACH ROW WHEN (NEW.status = 'accepted') EXECUTE FUNCTION interrupt_lost_mark()`)
	out, ok := DeliverNow(ctx, pool, provider, "https://app.test", hit.ws, hitPick.ID, repository.PickupEventReceived, "")
	exec(`DROP TRIGGER interrupt_mark ON pickup_notifications; DROP FUNCTION interrupt_lost_mark()`)
	if !ok || out.Status != repository.PickupMailAccepted {
		t.Fatalf("checkout send: %+v %v, want accepted by the provider", out, ok)
	}
	if status, _, _ := mailState(hitPick.ID, repository.PickupEventReceived); status != repository.PickupMailSending {
		t.Fatalf("confirmation after a lost mark: %s, want still sending", status)
	}
	if status, _, attempts := mailState(hitPick.ID, repository.PickupEventStoreReceived); status != repository.PickupMailPending || attempts != 0 {
		t.Fatalf("store alert before the restart: %s after %d attempts, want pending and never attempted", status, attempts)
	}

	// The worker restarts at once, while the dead sender's lease runs.
	clock := time.Now().Add(time.Second)
	worker := &Sender{DB: pool, Mail: provider, BaseURL: "https://app.test", Now: func() time.Time { return clock }}
	if n, err := worker.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("restarted worker sent %d (%v), want only the store alert", n, err)
	}
	// Then the lease runs out: unconfirmed, held for staff, not resent.
	clock = clock.Add(repository.PickupMailLease + time.Second)
	for range 3 {
		if n, err := worker.RunOnce(ctx); err != nil || n != 0 {
			t.Fatalf("later run sent %d (%v), want none", n, err)
		}
		clock = clock.Add(time.Hour)
	}
	if status, reason, _ := mailState(hitPick.ID, repository.PickupEventReceived); status != repository.PickupMailFailed || reason != "unconfirmed" {
		t.Fatalf("confirmation after the lease: %s %s, want failed unconfirmed", status, reason)
	}
	if status, _, attempts := mailState(hitPick.ID, repository.PickupEventStoreReceived); status != repository.PickupMailAccepted || attempts != 1 {
		t.Fatalf("store alert: %s after %d attempts, want accepted after 1", status, attempts)
	}
	// The retried checkout sends nothing either.
	if _, err := pickup(ctx, pool, hit, pickupToken(hit)); err == nil {
		t.Fatal("a retried checkout placed a second order")
	}
	if _, ok := DeliverNow(ctx, pool, provider, "https://app.test", hit.ws, hitPick.ID, repository.PickupEventReceived, ""); ok {
		t.Fatal("the uncertain confirmation could be claimed again")
	}

	// Each customer and store got each email exactly once, as in the
	// control run.
	for _, to := range []string{control.guestEmail, control.owner.Email, hit.guestEmail, hit.owner.Email} {
		if attempts, accepted := provider.counts(to); attempts != 1 || accepted != 1 {
			t.Errorf("%s: %d attempts, %d accepted; want exactly one", to, attempts, accepted)
		}
	}
	// Same orders, stock, ledger and outbox as the uninterrupted run.
	if got := snap(hit); got != want {
		t.Fatalf("interrupted run: %+v\ncontrol run:     %+v", got, want)
	}

	// A message the provider refuses outright is never retried, and one it
	// keeps deferring stops after PickupMailMaxAttempts.
	rejected, deferred := hit, hit
	rejected.guestEmail, deferred.guestEmail = "rejected@example.test", "deferred@example.test"
	provider.rule[rejected.guestEmail] = fmt.Errorf("smtp send: %w", &textproto.Error{Code: 550, Msg: "no such user"})
	provider.rule[deferred.guestEmail] = fmt.Errorf("smtp send: %w", &textproto.Error{Code: 421, Msg: "try later"})
	rejOrder, err := pickup(ctx, pool, rejected, strings.Repeat("r", 32))
	if err != nil {
		t.Fatal(err)
	}
	defOrder, err := pickup(ctx, pool, deferred, strings.Repeat("d", 32))
	if err != nil {
		t.Fatal(err)
	}
	clock = time.Now().Add(time.Second)
	for range 20 {
		if _, err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(repository.PickupMailRetryDelay(repository.PickupMailMaxAttempts) + time.Second)
	}
	if status, reason, attempts := mailState(rejOrder.ID, repository.PickupEventReceived); status != repository.PickupMailFailed || reason != "rejected" || attempts != 1 {
		t.Errorf("rejected email: %s %q after %d attempts, want failed rejected after 1", status, reason, attempts)
	}
	if a, _ := provider.counts(rejected.guestEmail); a != 1 {
		t.Errorf("rejected email was tried %d times, want 1", a)
	}
	if status, reason, attempts := mailState(defOrder.ID, repository.PickupEventReceived); status != repository.PickupMailFailed || reason != "gave up: deferred" || attempts != repository.PickupMailMaxAttempts {
		t.Errorf("deferred email: %s %q after %d attempts, want failed after %d", status, reason, attempts, repository.PickupMailMaxAttempts)
	}
	if a, _ := provider.counts(deferred.guestEmail); a != repository.PickupMailMaxAttempts {
		t.Errorf("deferred email was tried %d times, want %d", a, repository.PickupMailMaxAttempts)
	}
	if _, accepted := provider.counts(hit.owner.Email); accepted != 3 {
		t.Errorf("store alerts accepted: %d, want one per order (3)", accepted)
	}
}
