package pickupmail

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// stopMailer stops the worker during its first send, as a deploy does, and
// records how many emails were held as "sending" at that moment.
type stopMailer struct {
	pool          *pgxpool.Pool
	stop          context.CancelFunc
	sent, holding int
}

func (m *stopMailer) Send(context.Context, mail.Message) error {
	if m.sent == 0 {
		if err := m.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM pickup_notifications WHERE status = 'sending'`).Scan(&m.holding); err != nil {
			return err
		}
		m.stop()
	}
	m.sent++
	return nil
}

// A worker that is stopped mid-run must leave the emails it has not started
// queued. Claimed ones are never sent again: their lease runs out and they
// are marked "unconfirmed".
func TestStoppedSenderLeavesUnsentEmailsQueued(t *testing.T) {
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
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner, err := accounts.UpsertUser(ctx, "stop-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: "Stop shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws.ID, repository.Storefront{WorkspaceID: ws.ID, Slug: "stop-shop", DisplayName: "Stop Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var coffee int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'COF', 'Coffee', 10, 50, 'active', true, true, 10) RETURNING id`, ws.ID).Scan(&coffee); err != nil {
		t.Fatal(err)
	}
	// Two orders queue four emails.
	for _, token := range []string{"a", "b"} {
		if _, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
			WorkspaceID: ws.ID, Slug: "stop-shop", Name: "Ana Lee", Email: token + "@example.test", Phone: "555-0100",
			Token: strings.Repeat(token, 32), ExpectedCents: 1000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: coffee, Quantity: 1}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(status string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pickup_notifications WHERE status = $1`, status).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	now := time.Now().Add(time.Second) // queued rows are due from the database's NOW()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	mailer := &stopMailer{pool: pool, stop: stop}
	sender := &Sender{DB: pool, Mail: mailer, BaseURL: "https://app.test", Now: func() time.Time { return now }}

	if n, err := sender.RunOnce(runCtx); err != nil || n != 1 {
		t.Fatalf("stopped run: accepted %d, %v; want only the email already started", n, err)
	}
	if mailer.holding != 1 {
		t.Fatalf("%d emails held as sending at once, want 1", mailer.holding)
	}
	if p, a := count("pending"), count("accepted"); p != 3 || a != 1 {
		t.Fatalf("after the stop: %d pending, %d accepted; want 3 and 1", p, a)
	}
	// The next worker sends the rest.
	if n, err := sender.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("next run: accepted %d, %v; want 3", n, err)
	}
}
