package repository

import (
	"context"
	"errors"
	"os"
	"testing"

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
