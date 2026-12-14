package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Packs are a store-only way to sell: online pickup must refuse them.
func TestGuestPickupRefusesPacks(t *testing.T) {
	g := GuestPickup{
		WorkspaceID: 1, Slug: "shop", Name: "Ada", Email: "ada@example.com", Phone: "555-0100",
		Token: strings.Repeat("t", 40), ExpectedCents: 2500, UnitPrices: []int64{2500},
		Items: []domain.OrderItem{{ProductID: 7, PackID: 3, Quantity: 1}},
	}
	if err := g.validate(); !errors.Is(err, ErrGuestPickup) {
		t.Fatalf("a pack line must be refused online, got %v", err)
	}
	g.Items[0].PackID = 0
	if err := g.validate(); err != nil {
		t.Fatalf("the same single unit should be accepted: %v", err)
	}
}

// Integration: one online pickup, and a double tap of the same checkout.
// Runs only when TEST_DATABASE_URL points at a disposable database.
func TestOnlinePickupDoubleTapIntegration(t *testing.T) {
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
	// Unique per run: the shared test database keeps earlier runs.
	run := time.Now().UnixNano() % 1_000_000_000
	ws := newWorkspace(t, ctx, pool, fmt.Sprintf("online-packs-%d@example.com", run))
	slug := fmt.Sprintf("pack-online-%d", run)

	products := NewProductRepository(New(pool))
	soda, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: fmt.Sprintf("ONL-SODA-%d", run), Name: "Soda", Price: 1.50, StockQuantity: 24, Status: domain.ProductStatusActive}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveOnlinePublishing(ctx, pool, ws.ID, soda.ID, OnlinePublishing{Published: true, PriceCents: 1250, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address) VALUES ($1, $2, 'Pack Online', true, '12 Main St')`, ws.ID, slug); err != nil {
		t.Fatal(err)
	}

	token := strings.Repeat("k", 40)
	pickup := GuestPickup{
		WorkspaceID: ws.ID, Slug: slug, Name: "Ada Lovelace", Email: fmt.Sprintf("ada-online-%d@example.com", run), Phone: "555-0101",
		Token: token, ExpectedCents: 2500, UnitPrices: []int64{1250},
		Items: []domain.OrderItem{{ProductID: soda.ID, Quantity: 2}},
	}
	first, err := CreateGuestPickup(ctx, pool, pickup)
	if err != nil {
		t.Fatalf("pickup: %v", err)
	}
	var channel string
	if err := pool.QueryRow(ctx, `SELECT channel FROM orders WHERE id=$1`, first.ID).Scan(&channel); err != nil || channel != domain.OrderChannelOnlinePickup || domain.Cents(first.Total) != 2500 {
		t.Fatalf("pickup order: channel %q total %v, %v", channel, first.Total, err)
	}

	// The same checkout sent again (a double tap): refused, and no second order.
	_, err = CreateGuestPickup(ctx, pool, pickup)
	var placed *ErrAlreadyPlaced
	if !errors.As(err, &placed) || placed.ID != first.ID {
		t.Fatalf("double tap: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE workspace_id=$1 AND client_token=$2`, ws.ID, token).Scan(&n); err != nil || n != 1 {
		t.Fatalf("orders with that token = %d, %v", n, err)
	}
}
