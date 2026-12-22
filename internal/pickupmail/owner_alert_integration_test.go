package pickupmail

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestPickupStoreAlertGoesOnlyToVerifiedOwner (#1281): a new pickup order
// alert never goes to the store's public contact address. With no verified
// owner email nothing is queued and only a count is kept; once the owner's
// email is verified the alert goes to it. An alert queued for the contact
// address before the fix is redirected to the verified owner when sent.
func TestPickupStoreAlertGoesOnlyToVerifiedOwner(t *testing.T) {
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
	owner, err := accounts.UpsertUser(ctx, "alert-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: "Alert shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws.ID, repository.Storefront{WorkspaceID: ws.ID, Slug: "alert-shop", DisplayName: "Alert Shop",
		ContactEmail: "public-desk@example.test", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var coffee int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'COF', 'Coffee', 10, 50, 'active', true, true, 10) RETURNING id`, ws.ID).Scan(&coffee); err != nil {
		t.Fatal(err)
	}
	place := func(token string) domain.Order {
		t.Helper()
		o, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
			WorkspaceID: ws.ID, Slug: "alert-shop", Name: "Ana Lee", Email: "ana@example.test", Phone: "555-0100",
			Token: strings.Repeat(token, 32), ExpectedCents: 1000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: coffee, Quantity: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	alertTo := func(orderID int) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT recipient FROM pickup_notifications WHERE order_id = $1 AND event = 'store_received'`, orderID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var to string
			if err := rows.Scan(&to); err != nil {
				t.Fatal(err)
			}
			out = append(out, to)
		}
		return out
	}

	// Owner not verified: no alert to anyone, the public contact included;
	// the customer's confirmation is still queued.
	before := repository.PickupAlertsWithoutOwner()
	first := place("a")
	if got := alertTo(first.ID); len(got) != 0 {
		t.Fatalf("unverified owner: store alert queued to %q, want none", got)
	}
	if got := repository.PickupAlertsWithoutOwner() - before; got != 1 {
		t.Fatalf("alerts counted without owner = %d, want 1", got)
	}
	var confirmations int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pickup_notifications WHERE order_id = $1 AND event = 'received'`, first.ID).Scan(&confirmations); err != nil || confirmations != 1 {
		t.Fatalf("customer confirmation queued %d (%v), want 1", confirmations, err)
	}

	// Verified: the alert goes to the owner's sign-in email, not the contact.
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	second := place("b")
	if got := alertTo(second.ID); len(got) != 1 || got[0] != "alert-owner@example.test" {
		t.Fatalf("verified owner: store alert queued to %q, want the owner only", got)
	}

	// An alert queued for the public contact before the fix is sent to the
	// verified owner instead.
	if _, err := pool.Exec(ctx, `INSERT INTO pickup_notifications (workspace_id, order_id, event, recipient) VALUES ($1, $2, 'store_received', 'public-desk@example.test')`, ws.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	mailer := &fakeMailer{}
	sender := &Sender{DB: pool, Mail: mailer, BaseURL: "https://app.test", Now: func() time.Time { return time.Now().Add(time.Second) }}
	if _, err := sender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	alerts := 0
	for _, m := range mailer.sent {
		if m.To == "public-desk@example.test" {
			t.Fatalf("an email went to the public contact address: %q", m.Subject)
		}
		if strings.HasPrefix(m.Subject, "New pickup order") {
			alerts++
			if m.To != "alert-owner@example.test" {
				t.Fatalf("store alert sent to %q, want the verified owner", m.To)
			}
		}
	}
	if alerts != 2 {
		t.Fatalf("store alerts sent = %d, want 2", alerts)
	}

	// The owner loses verification (e.g. the email changed): a queued alert
	// is dropped, not sent to the contact address.
	third := place("c")
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NULL WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	mailer.sent = nil
	if _, err := sender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, m := range mailer.sent {
		if strings.HasPrefix(m.Subject, "New pickup order") {
			t.Fatalf("store alert sent to %q with no verified owner", m.To)
		}
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM pickup_notifications WHERE order_id = $1 AND event = 'store_received'`, third.ID).Scan(&status); err != nil || status != repository.PickupMailSuppressed {
		t.Fatalf("alert without verified owner: status %q (%v), want suppressed", status, err)
	}
}
