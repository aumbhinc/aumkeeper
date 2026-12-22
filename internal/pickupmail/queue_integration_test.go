package pickupmail

import (
	"context"
	"fmt"
	"net/textproto"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeMailer records sends and fails the next sends with queued errors.
type fakeMailer struct {
	mu   sync.Mutex
	sent []mail.Message
	errs []error
}

func (f *fakeMailer) Send(_ context.Context, m mail.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		if err != nil {
			return err
		}
	}
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeMailer) count(subject string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.sent {
		if strings.Contains(m.Subject, subject) {
			n++
		}
	}
	return n
}

// TestPickupMailQueue runs the queue against a real database: emails
// commit with the order, temporary failures retry with backoff, uncertain
// sends and abandoned leases stop for a person, two workers never send the
// same email, a cancellation drops stale emails, and resend requeues.
func TestPickupMailQueue(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner, err := accounts.UpsertUser(ctx, "queue-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	// Store alerts go only to a verified owner email (#1281).
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: "Queue shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws.ID, repository.Storefront{WorkspaceID: ws.ID, Slug: "queue-shop", DisplayName: "Queue Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var coffee int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'COF', 'Coffee', 10, 50, 'active', true, true, 10) RETURNING id`, ws.ID).Scan(&coffee); err != nil {
		t.Fatal(err)
	}
	place := func(token, email string) domain.Order {
		t.Helper()
		o, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
			WorkspaceID: ws.ID, Slug: "queue-shop", Name: "Ana Lee", Email: email, Phone: "555-0100",
			Token: strings.Repeat(token, 32), ExpectedCents: 1000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: coffee, Quantity: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	state := func(orderID int, event string) (status, reason string, attempts int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT status, reason, attempts FROM pickup_notifications WHERE order_id = $1 AND event = $2`,
			orderID, event).Scan(&status, &reason, &attempts); err != nil {
			t.Fatalf("order %d %s: %v", orderID, event, err)
		}
		return
	}

	now := time.Now()
	clock := func() time.Time { return now }
	mailer := &fakeMailer{}
	sender := &Sender{DB: pool, Mail: mailer, BaseURL: "https://app.test", Now: clock}

	// Checkout queues the store alert and the confirmation with the order.
	first := place("a", "ana@example.test")
	now = time.Now().Add(time.Second) // queued rows are due from the database's NOW()
	var queued int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pickup_notifications WHERE order_id = $1 AND status = 'pending'`, first.ID).Scan(&queued); err != nil || queued != 2 {
		t.Fatalf("queued at checkout: %d, %v", queued, err)
	}
	if status, _, _ := state(first.ID, repository.PickupEventStoreReceived); status != "pending" {
		t.Fatalf("store alert %s", status)
	}
	var to string
	if err := pool.QueryRow(ctx, `SELECT recipient FROM pickup_notifications WHERE order_id = $1 AND event = 'store_received'`, first.ID).Scan(&to); err != nil || to != "queue-owner@example.test" {
		t.Fatalf("store alert goes to %q (%v), want the owner", to, err)
	}
	// Queuing again is a no-op.
	if n, err := repository.EnqueuePickupMail(ctx, pool, first.ID, repository.PickupEventReceived); err != nil || n != 0 {
		t.Fatalf("duplicate enqueue: %d, %v", n, err)
	}

	// The mail server defers the first two sends: both retry later.
	mailer.errs = []error{fmt.Errorf("smtp send: %w", &textproto.Error{Code: 421, Msg: "busy"}), fmt.Errorf("smtp send: %w", &textproto.Error{Code: 421, Msg: "busy"})}
	if n, err := sender.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("deferred run: %d, %v", n, err)
	}
	if status, reason, attempts := state(first.ID, repository.PickupEventReceived); status != "pending" || reason != "deferred" || attempts != 1 {
		t.Fatalf("after deferral: %s %s %d", status, reason, attempts)
	}
	// Not due yet.
	if n, _ := sender.RunOnce(ctx); n != 0 {
		t.Fatal("a deferred email was retried before its backoff")
	}
	now = now.Add(repository.PickupMailRetryDelay(1) + time.Second)
	if n, err := sender.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("retry run: %d, %v", n, err)
	}
	if mailer.count("Your pickup order") != 1 || mailer.count("New pickup order") != 1 {
		t.Fatalf("sent: %+v", mailer.sent)
	}
	if status, _, _ := state(first.ID, repository.PickupEventReceived); status != "accepted" {
		t.Fatalf("after retry: %s", status)
	}

	// Two workers at once never send the same email twice.
	second := place("b", "ben@example.test")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := &Sender{DB: pool, Mail: mailer, BaseURL: "https://app.test", Now: clock}
			if _, err := other.RunOnce(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := mailer.count("Your pickup order " + domain.Order{Number: second.Number}.Code()); got != 1 {
		t.Fatalf("concurrent workers sent the confirmation %d times", got)
	}

	// A send with an unknown outcome is not retried.
	third := place("c", "cy@example.test")
	mailer.errs = []error{nil, fmt.Errorf("smtp send: %w", context.DeadlineExceeded)}
	if _, err := sender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if status, reason, _ := state(third.ID, repository.PickupEventReceived); status != "failed" || reason != "unconfirmed" {
		t.Fatalf("uncertain send: %s %s", status, reason)
	}
	now = now.Add(5 * time.Hour)
	before := len(mailer.sent)
	if _, err := sender.RunOnce(ctx); err != nil || len(mailer.sent) != before {
		t.Fatal("an uncertain email was sent again automatically")
	}

	// A worker that dies mid-send leaves a lease; it expires as unconfirmed.
	fourth := place("d", "di@example.test")
	if _, err := repository.ClaimPickupMail(ctx, pool, ws.ID, fourth.ID, repository.PickupEventReceived, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(repository.PickupMailLease + time.Second)
	if _, err := sender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if status, reason, _ := state(fourth.ID, repository.PickupEventReceived); status != "failed" || reason != "unconfirmed" {
		t.Fatalf("abandoned send: %s %s", status, reason)
	}

	// Staff resend puts it back and records who asked.
	repo := repository.NewPickupWorkflowRepository(repository.New(pool))
	if n, err := repo.ResendPickupMail(ctx, ws.ID, fourth.ID, owner.ID); err != nil || n != 1 {
		t.Fatalf("resend: %d, %v", n, err)
	}
	if _, err := sender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var resentBy int
	if err := pool.QueryRow(ctx, `SELECT resent_by FROM pickup_notifications WHERE order_id = $1 AND event = 'received'`, fourth.ID).Scan(&resentBy); err != nil || resentBy != owner.ID {
		t.Fatalf("resent_by = %d, %v", resentBy, err)
	}
	if status, _, _ := state(fourth.ID, repository.PickupEventReceived); status != "accepted" {
		t.Fatalf("after resend: %s", status)
	}
	// Another workspace can't resend it.
	if n, _ := repo.ResendPickupMail(ctx, ws.ID+1000, third.ID, owner.ID); n != 0 {
		t.Fatal("resend crossed workspaces")
	}

	// Mail that waited too long is not sent late.
	stale := place("e", "ed@example.test")
	now = now.Add(repository.PickupMailMaxAge + time.Hour)
	before = len(mailer.sent)
	if _, err := sender.RunOnce(ctx); err != nil || len(mailer.sent) != before {
		t.Fatalf("old email sent late (%v)", err)
	}
	if status, reason, _ := state(stale.ID, repository.PickupEventReceived); status != "failed" || reason != "expired" {
		t.Fatalf("old email: %s %s", status, reason)
	}

	// Cancelling drops the queued confirmation and queues a cancellation.
	fifth := place("f", "fi@example.test")
	now = time.Now().Add(time.Second)
	if _, err := repo.Transition(ctx, ws.ID, fifth.ID, repository.PickupAction{
		Action: "decline", Version: 0, EventKey: "queue-decline-fifth-0001", Reason: "Closed today", Actor: owner,
	}); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := state(fifth.ID, repository.PickupEventReceived); status != "suppressed" {
		t.Fatalf("confirmation after cancel: %s", status)
	}
	if _, err := sender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := state(fifth.ID, repository.PickupEventCancelled); status != "accepted" {
		t.Fatalf("cancellation email: %s", status)
	}
}
