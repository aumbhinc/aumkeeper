package repository

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test (#1117): damaged, expired or lost stock for a period, at
// the cost when it was taken out, scoped to one business. Runs only with
// TEST_DATABASE_URL pointing at a disposable, migrated database.
func TestWasteReportIntegration(t *testing.T) {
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

	// Fresh businesses each run, so the test needs no truncation.
	run := time.Now().UnixNano()
	email := func(who string) string { return fmt.Sprintf("waste-%s-%d@example.com", who, run) }
	ws := newWorkspace(t, ctx, pool, email("a"))
	other := newWorkspace(t, ctx, pool, email("b"))
	products := NewProductRepository(New(pool))
	mk := func(wsID int, name, sku string, cost float64) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: wsID, SKU: sku, Name: name, Unit: "each", Price: 10, Cost: cost, StockQuantity: 100, Status: "active"}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	milk := mk(ws.ID, "Milk", "MILK", 2.10)            // cost changes after one loss
	bread := mk(ws.ID, "Bread", "BREAD", 1.25)         // steady cost
	eggs := mk(ws.ID, "Eggs", "EGGS", 0)               // no cost entered
	salt := mk(ws.ID, "Salt", "SALT", 0.80)            // unreadable history line after the loss
	theirs := mk(other.ID, "Milk", "THEIR-MILK", 9.99) // another business

	at := func(day, hour int) time.Time { return time.Date(2026, 11, day, hour, 0, 0, 0, time.UTC) }
	move := func(wsID, productID, change int, reason string, when time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at)
			VALUES ($1, $2, $3, 50, $4, $5)`, wsID, productID, change, reason, when); err != nil {
			t.Fatal(err)
		}
	}
	event := func(wsID, productID int, summary string, when time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO product_events (workspace_id, product_id, summary, created_at)
			VALUES ($1, $2, $3, $4)`, wsID, productID, summary, when); err != nil {
			t.Fatal(err)
		}
	}

	// Milk: 3 lost on Nov 3 at $1.80, the cost then moved to $2.00 and (by a
	// delivery) to $2.10; 2 lost on Nov 6 at $2.00; 1 lost on Nov 9 at $2.10.
	move(ws.ID, milk.ID, -3, domain.StockDamaged, at(3, 12))
	event(ws.ID, milk.ID, "Cost $1.80 → $2.00", at(4, 9))
	move(ws.ID, milk.ID, -2, domain.StockDamaged, at(6, 12))
	event(ws.ID, milk.ID, "Price $3.00 → $3.20", at(7, 9)) // not a cost change
	event(ws.ID, milk.ID, "Cost $2.00 → $2.10 from a delivery of 24 (average with 5 on hand)", at(8, 9))
	move(ws.ID, milk.ID, -1, domain.StockDamaged, at(9, 12))
	// Bread: 4 lost, current cost $1.25. Its sale and count don't count.
	move(ws.ID, bread.ID, -4, domain.StockDamaged, at(5, 12))
	move(ws.ID, bread.ID, -6, domain.StockSale, at(5, 13))
	move(ws.ID, bread.ID, -2, domain.StockCounted, at(5, 14))
	// Eggs: no cost. Salt: a cost line that can't be read follows the loss.
	move(ws.ID, eggs.ID, -5, domain.StockDamaged, at(5, 12))
	move(ws.ID, salt.ID, -1, domain.StockDamaged, at(5, 12))
	event(ws.ID, salt.ID, "Cost changed", at(6, 9))
	// Outside the period, and another business inside it.
	move(ws.ID, bread.ID, -7, domain.StockDamaged, at(20, 12))
	move(other.ID, theirs.ID, -8, domain.StockDamaged, at(5, 12))

	repo := NewReportRepository(New(pool))
	got, err := repo.Waste(ctx, ws.ID, at(1, 0), at(15, 0))
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.WasteLine{
		{ProductID: bread.ID, Name: "Bread", SKU: "BREAD", Unit: "each", Units: 4, CostCents: 500, CostKnown: true},
		{ProductID: eggs.ID, Name: "Eggs", SKU: "EGGS", Unit: "each", Units: 5, Reason: domain.WasteNoCost},
		{ProductID: milk.ID, Name: "Milk", SKU: "MILK", Unit: "each", Units: 6, CostCents: 3*180 + 2*200 + 1*210, CostKnown: true},
		{ProductID: salt.ID, Name: "Salt", SKU: "SALT", Unit: "each", Units: 1, Reason: domain.WasteCostUnreadable},
	}
	if len(got.Lines) != len(want) {
		t.Fatalf("lines = %+v; want %+v", got.Lines, want)
	}
	var sum int64
	for i := range want {
		if got.Lines[i] != want[i] {
			t.Errorf("line %d = %+v; want %+v", i, got.Lines[i], want[i])
		}
		if got.Lines[i].CostKnown {
			sum += got.Lines[i].CostCents
		}
	}
	if got.CostCents != sum || got.CostCents != 500+1150 {
		t.Errorf("total = %d cents; lines sum to %d; want 1650", got.CostCents, sum)
	}
	if got.Units != 16 || got.UnknownLines != 2 {
		t.Errorf("units %d unknown %d; want 16 and 2", got.Units, got.UnknownLines)
	}

	// Part of a product's loss without a cost: the cost was cleared, a loss
	// was recorded, and the cost was entered again. The line shows no total.
	event(ws.ID, bread.ID, "Cost $1.25 → $0.00", at(9, 9))
	move(ws.ID, bread.ID, -1, domain.StockDamaged, at(10, 12))
	event(ws.ID, bread.ID, "Cost $0.00 → $1.25", at(11, 9))
	got, err = repo.Waste(ctx, ws.ID, at(1, 0), at(15, 0))
	if err != nil {
		t.Fatal(err)
	}
	if b := got.Lines[0]; b.Name != "Bread" || b.CostKnown || b.CostCents != 0 || b.Units != 5 || b.Reason != domain.WasteSomeCostMissing {
		t.Errorf("bread with one loss at no cost = %+v", b)
	}
	if got.CostCents != 1150 || got.UnknownLines != 3 {
		t.Errorf("total %d unknown %d; want 1150 and 3", got.CostCents, got.UnknownLines)
	}

	// The other business sees only its own loss.
	theirsGot, err := repo.Waste(ctx, other.ID, at(1, 0), at(15, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(theirsGot.Lines) != 1 || theirsGot.Lines[0].ProductID != theirs.ID || theirsGot.CostCents != 8*999 {
		t.Errorf("other business = %+v", theirsGot)
	}

	// A loss recorded the usual way, through AdjustStock, is read too.
	fresh := newWorkspace(t, ctx, pool, email("c"))
	jam := mk(fresh.ID, "Jam", "JAM", 3.40)
	if _, err := products.AdjustStock(ctx, fresh.ID, jam.ID, -2, nil, domain.StockDamaged, "dropped", domain.User{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	live, err := repo.Waste(ctx, fresh.ID, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(live.Lines) != 1 || live.Lines[0].Units != 2 || live.CostCents != 680 {
		t.Errorf("adjusted loss = %+v", live)
	}
}
