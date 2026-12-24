package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestServiceInquiries (#1192 WP06): only items marked for quote requests
// take them, without pickup or a price; a resent form is stored once; the
// hourly caps hold; and an owner sees and changes only their own requests.
func TestServiceInquiries(t *testing.T) {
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

	glass := newWorkspace(t, ctx, pool, "inquiry-glass@example.test")
	other := newWorkspace(t, ctx, pool, "inquiry-other@example.test")
	// A service business: no pickup address at all.
	if err := SaveStorefront(ctx, pool, glass.ID, Storefront{WorkspaceID: glass.ID, Slug: "inquiry-glass", DisplayName: "Glass", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var repair, retail int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, status) VALUES ($1, 'REPAIR', 'Window repair', 0, 'active') RETURNING id`, glass.ID).Scan(&repair); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status) VALUES ($1, 'CLEANER', 'Glass cleaner', 5, 3, 'active') RETURNING id`, glass.ID).Scan(&retail); err != nil {
		t.Fatal(err)
	}

	// Quote requests only, price on request: allowed without pickup.
	if err := SaveOnlinePublishing(ctx, pool, glass.ID, repair, OnlinePublishing{Published: true, Inquiry: true}); err != nil {
		t.Fatalf("publish a quote-only service: %v", err)
	}
	if err := SaveOnlinePublishing(ctx, pool, glass.ID, retail, OnlinePublishing{Published: true, PriceCents: 500}); err == nil {
		t.Fatal("published with no way to order or ask")
	}
	if err := SaveOnlinePublishing(ctx, pool, glass.ID, retail, OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if got, err := GetProductOnline(ctx, pool, glass.ID, repair); err != nil || !got.Inquiry || got.Pickup || !got.Published {
		t.Fatalf("GetProductOnline = %+v, %v", got, err)
	}

	store, err := PublicStorefront(ctx, pool, "inquiry-glass")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := PublicCatalogFiltered(ctx, pool, store, CatalogFilter{})
	if err != nil || len(catalog) != 2 {
		t.Fatalf("catalog = %+v, %v", catalog, err)
	}
	for _, p := range catalog {
		if p.ID == repair && (!p.Inquiry || p.Pickup || p.PriceCents != 0) {
			t.Fatalf("service in catalog: %+v", p)
		}
	}
	if p, err := PublicInquiryProduct(ctx, pool, store, repair); err != nil || p.Name != "Window repair" || p.PriceCents != 0 {
		t.Fatalf("PublicInquiryProduct = %+v, %v", p, err)
	}
	if _, err := PublicInquiryProduct(ctx, pool, store, retail); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a pickup-only product took a request: %v", err)
	}

	caps := InquiryCaps{PerStorePerHour: 3, PerContactPerHour: 2}
	in := NewInquiry{WorkspaceID: glass.ID, ProductID: repair, Name: "Ana", Phone: "555-010-0100", Message: "Cracked storefront window, 4x6 ft", Token: "token-aaaaaaaaaaaaaaaa"}
	first, repeat, err := CreateServiceInquiry(ctx, pool, in, caps)
	if err != nil || repeat || first <= 0 {
		t.Fatalf("first request: %d %t %v", first, repeat, err)
	}
	again, repeat, err := CreateServiceInquiry(ctx, pool, in, caps)
	if err != nil || !repeat || again != first {
		t.Fatalf("resent form must be stored once: %d %t %v", again, repeat, err)
	}
	in.Token = "token-bbbbbbbbbbbbbbbb"
	if _, _, err := CreateServiceInquiry(ctx, pool, in, caps); err != nil {
		t.Fatal(err)
	}
	in.Token = "token-cccccccccccccccc"
	if _, _, err := CreateServiceInquiry(ctx, pool, in, caps); !errors.Is(err, ErrInquiryLimit) {
		t.Fatalf("third request from one phone in an hour: %v", err)
	}
	in.Phone, in.Email = "", "bo@example.test"
	if _, _, err := CreateServiceInquiry(ctx, pool, in, caps); err != nil {
		t.Fatal(err)
	}
	in.Email, in.Token = "cy@example.test", "token-dddddddddddddddd"
	if _, _, err := CreateServiceInquiry(ctx, pool, in, caps); !errors.Is(err, ErrInquiryLimit) {
		t.Fatalf("fourth request to one store in an hour: %v", err)
	}

	open, err := ListServiceInquiries(ctx, pool, glass.ID, true)
	if err != nil || len(open) != 3 || open[0].ProductName != "Window repair" || open[0].Status != "new" {
		t.Fatalf("open requests = %+v, %v", open, err)
	}
	if n, err := CountNewServiceInquiries(ctx, pool, glass.ID); err != nil || n != 3 {
		t.Fatalf("new count = %d, %v", n, err)
	}
	if mine, err := ListServiceInquiries(ctx, pool, other.ID, true); err != nil || len(mine) != 0 {
		t.Fatalf("another business sees requests: %+v, %v", mine, err)
	}
	if err := SetServiceInquiryStatus(ctx, pool, other.ID, first, "closed"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("another business changed a request: %v", err)
	}
	if err := SetServiceInquiryStatus(ctx, pool, glass.ID, first, "deleted"); err == nil {
		t.Fatal("unknown status accepted")
	}
	if err := SetServiceInquiryStatus(ctx, pool, glass.ID, first, "closed"); err != nil {
		t.Fatal(err)
	}
	if closed, err := ListServiceInquiries(ctx, pool, glass.ID, false); err != nil || len(closed) != 1 || closed[0].ID != first {
		t.Fatalf("closed requests = %+v, %v", closed, err)
	}
	if n, _ := CountNewServiceInquiries(ctx, pool, glass.ID); n != 2 {
		t.Fatalf("new count after closing = %d", n)
	}
}

// TestQuoteAlertRecipient (privacy hold on #1221, queue from #1311): a new
// quote request queues its owner alert with the request, addressed to the
// owner's verified sign-in email (verifiedOwnerEmailSQL), never the store's
// public contact address, and queues nothing when no owner is verified. A
// resent form queues no second alert, and the recipient is looked up again
// when the alert is claimed.
func TestQuoteAlertRecipient(t *testing.T) {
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

	ws := newWorkspace(t, ctx, pool, "alert-owner@example.test")
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: "alert-store", DisplayName: "Alert", Enabled: true, ContactEmail: "store-contact@example.test"}); err != nil {
		t.Fatal(err)
	}
	var contact string
	if err := pool.QueryRow(ctx, `SELECT contact_email FROM storefronts WHERE workspace_id = $1`, ws.ID).Scan(&contact); err != nil || contact != "store-contact@example.test" {
		t.Fatalf("public contact not stored: %q, %v", contact, err)
	}
	ask := func(workspaceID int, token string) int64 {
		t.Helper()
		id, repeat, err := CreateServiceInquiry(ctx, pool, NewInquiry{WorkspaceID: workspaceID, Name: "A customer",
			Email: "asker@example.test", Message: "Please quote", Token: token}, InquiryCaps{})
		if err != nil || repeat {
			t.Fatalf("create inquiry: repeat=%t, %v", repeat, err)
		}
		return id
	}
	alerts := func(inquiryID int64) (n int, to string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(max(recipient), '') FROM pickup_notifications
			WHERE inquiry_id = $1 AND event = 'quote_received'`, inquiryID).Scan(&n, &to); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Not yet verified: nothing queued, even with a public contact on file.
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NULL`); err != nil {
		t.Fatal(err)
	}
	before := QuoteAlertsWithoutOwner()
	if n, to := alerts(ask(ws.ID, "unverified-owner-0001")); n != 0 {
		t.Fatalf("no verified owner: queued %d alert(s) to %q", n, to)
	}
	if QuoteAlertsWithoutOwner() != before+1 {
		t.Fatal("skipped alert not counted")
	}

	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE email = 'alert-owner@example.test'`); err != nil {
		t.Fatal(err)
	}
	id := ask(ws.ID, "verified-owner-00001")
	if n, to := alerts(id); n != 1 || to != "alert-owner@example.test" {
		t.Fatalf("verified owner: %d alert(s) to %q", n, to)
	}
	// The same form again stores nothing and queues nothing.
	if again, repeat, err := CreateServiceInquiry(ctx, pool, NewInquiry{WorkspaceID: ws.ID, Name: "A customer",
		Email: "asker@example.test", Message: "Please quote", Token: "verified-owner-00001"}, InquiryCaps{}); err != nil || !repeat || again != id {
		t.Fatalf("resend: id=%d repeat=%t, %v", again, repeat, err)
	}
	if n, _ := alerts(id); n != 1 {
		t.Fatalf("resend queued %d alerts", n)
	}

	// The recipient is looked up again at claim time.
	m, err := ClaimQuoteAlert(ctx, pool, ws.ID, id, time.Now())
	if err != nil || m.Recipient != "alert-owner@example.test" || m.InquiryID != id || m.OrderID != 0 || m.Event != PickupEventQuoteReceived {
		t.Fatalf("claim: %+v, %v", m, err)
	}
	if _, err := ClaimQuoteAlert(ctx, pool, ws.ID, id, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second claim: %v", err)
	}

	// Another business's verified owner is never chosen.
	other := newWorkspace(t, ctx, pool, "alert-other@example.test")
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NULL WHERE email = 'alert-other@example.test'`); err != nil {
		t.Fatal(err)
	}
	if n, to := alerts(ask(other.ID, "other-workspace-0001")); n != 0 {
		t.Fatalf("other workspace: %d alert(s) to %q", n, to)
	}
}
