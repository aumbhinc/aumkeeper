package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test for the order lookup and history: runs only when
// TEST_DATABASE_URL points at a disposable database. Never point it at
// production.
func TestOrderTimelineIntegration(t *testing.T) {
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
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "timeline-owner@example.test")
	neighbor := newWorkspace(t, ctx, pool, "timeline-neighbor@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws.ID, SKU: "TL-1", Name: "Rice 1kg", Unit: "each", Price: 10,
		Cost: 6, StockQuantity: 5, Status: domain.ProductStatusActive,
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	orders := NewOrderRepository(repos)
	timeline := NewOrderTimelineRepository(repos)
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	o, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 2}},
	}, []domain.InvoicePayment{{Amount: 20, Method: domain.PayCash}}, actor.ID, day)
	if err != nil {
		t.Fatal(err)
	}

	// The history: the sale, its payment, the stock it took, and the
	// fulfilment, which a counter sale records at the same moment.
	events, err := timeline.Events(ctx, ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range events {
		kinds[e.Kind]++
		if !e.Timed {
			t.Fatalf("a sale placed fulfilled should be fully timed: %+v", e)
		}
	}
	if kinds[domain.OrderEventSale] != 1 || kinds[domain.OrderEventPayment] != 1 || kinds[domain.OrderEventStock] != 1 || kinds[domain.OrderEventStatus] != 1 || kinds[domain.OrderEventMissing] != 0 {
		t.Fatalf("events by kind: %v in %+v", kinds, events)
	}
	if events[0].Kind != domain.OrderEventSale {
		t.Fatalf("the sale should come first: %+v", events)
	}

	// Another business cannot read this order's history.
	if _, err := timeline.Events(ctx, neighbor.ID, o.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace timeline: %v", err)
	}

	// Changed after the sale, the fulfilment time is not known: the event is
	// untimed and sorts last.
	if _, err := pool.Exec(ctx, `UPDATE orders SET updated_at = created_at + interval '1 hour' WHERE id = $1`, o.ID); err != nil {
		t.Fatal(err)
	}
	events, _ = timeline.Events(ctx, ws.ID, o.ID)
	if last := events[len(events)-1]; last.Kind != domain.OrderEventStatus || last.Timed || last.Title != "Fulfilled" {
		t.Fatalf("untimed fulfilment: %+v", last)
	}

	// Search by receipt number, date, customer name, and filters.
	find := func(s domain.OrderSearch) []domain.Order {
		t.Helper()
		got, err := timeline.Search(ctx, ws.ID, s, 50)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := find(domain.OrderSearch{Number: o.Number}); len(got) != 1 || got[0].ID != o.ID {
		t.Fatalf("by number: %+v", got)
	}
	if got := find(domain.OrderSearch{Number: o.Number + 1}); len(got) != 0 {
		t.Fatalf("missing number matched: %+v", got)
	}
	if got := find(domain.OrderSearch{Date: "2026-12-09"}); len(got) != 1 {
		t.Fatalf("by date: %+v", got)
	}
	if got := find(domain.OrderSearch{Date: "2026-12-10"}); len(got) != 0 {
		t.Fatalf("other date matched: %+v", got)
	}
	if got := find(domain.OrderSearch{Text: "walk"}); len(got) != 1 {
		t.Fatalf("by customer name: %+v", got)
	}
	// A typed % must not match everything.
	if got := find(domain.OrderSearch{Text: "%"}); len(got) != 0 {
		t.Fatalf("percent sign acted as a wildcard: %+v", got)
	}
	if got := find(domain.OrderSearch{Status: domain.OrderStatusFulfilled, Channel: domain.OrderChannelCounter}); len(got) != 1 {
		t.Fatalf("status and channel filter: %+v", got)
	}
	if got := find(domain.OrderSearch{Number: o.Number, Status: domain.OrderStatusOpen}); len(got) != 0 {
		t.Fatalf("status filter did not narrow: %+v", got)
	}
	if got := find(domain.OrderSearch{Number: o.Number}); len(got) != 1 {
		t.Fatalf("owner cannot find own order: %+v", got)
	}
	if got, _ := timeline.Search(ctx, neighbor.ID, domain.OrderSearch{Number: o.Number}, 50); len(got) != 0 {
		t.Fatalf("cross-workspace search: %+v", got)
	}
}
