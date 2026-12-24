package repository

import (
	"context"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test for the dine-in / takeaway choice on an order (#1154):
// runs only when TEST_DATABASE_URL points at a disposable database. Never
// point it at production.
func TestOrderServiceIntegration(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "service-owner@example.test")
	neighbor := newWorkspace(t, ctx, pool, "service-neighbor@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws.ID, SKU: "SV-1", Name: "Plate", Unit: "each", Price: 10,
		Cost: 4, StockQuantity: 20, Status: domain.ProductStatusActive,
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	neighborProduct, err := NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: neighbor.ID, SKU: "SV-N1", Name: "Plate", Unit: "each", Price: 10,
		Cost: 4, StockQuantity: 20, Status: domain.ProductStatusActive,
	}, domain.User{ID: neighbor.CreatedBy})
	if err != nil {
		t.Fatal(err)
	}
	orders := NewOrderRepository(repos)
	timeline := NewOrderTimelineRepository(repos)
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	sell := func(service string) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{
			WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
			Service: service, Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}},
		}, []domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, actor.ID, day)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	dineIn := sell(domain.OrderServiceDineIn)
	takeaway := sell(domain.OrderServiceTakeaway)
	unstated := sell("")

	// Each value is stored and read back.
	for _, c := range []struct {
		id   int
		want string
	}{{dineIn.ID, domain.OrderServiceDineIn}, {takeaway.ID, domain.OrderServiceTakeaway}, {unstated.ID, ""}} {
		got, err := orders.Get(ctx, ws.ID, c.id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Service != c.want {
			t.Errorf("order %d service = %q, want %q", c.id, got.Service, c.want)
		}
	}
	listed, err := orders.List(ctx, ws.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]string{}
	for _, o := range listed {
		seen[o.ID] = o.Service
	}
	if seen[dineIn.ID] != domain.OrderServiceDineIn || seen[takeaway.ID] != domain.OrderServiceTakeaway || seen[unstated.ID] != "" {
		t.Errorf("listed services: %v", seen)
	}

	// The database refuses a value outside the three.
	if _, err := pool.Exec(ctx, `UPDATE orders SET service = 'patio' WHERE id = $1`, dineIn.ID); err == nil {
		t.Error("the service check should refuse an unknown value")
	}

	// Filter by service, alone and with other filters.
	find := func(workspaceID int, s domain.OrderSearch) []domain.Order {
		t.Helper()
		got, err := timeline.Search(ctx, workspaceID, s, 50)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceDineIn}); len(got) != 1 || got[0].ID != dineIn.ID || got[0].Service != domain.OrderServiceDineIn {
		t.Fatalf("dine-in filter: %+v", got)
	}
	if got := find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceTakeaway}); len(got) != 1 || got[0].ID != takeaway.ID {
		t.Fatalf("takeaway filter: %+v", got)
	}
	if got := find(ws.ID, domain.OrderSearch{Status: domain.OrderStatusOpen, Service: domain.OrderServiceTakeaway}); len(got) != 0 {
		t.Fatalf("takeaway orders are fulfilled, not open: %+v", got)
	}
	if got := find(ws.ID, domain.OrderSearch{Number: dineIn.Number}); len(got) != 1 || got[0].Service != domain.OrderServiceDineIn {
		t.Fatalf("lookup by number carries the service: %+v", got)
	}

	// An online pickup order keeps service '' (no data change) but the
	// Takeaway filter includes it (#1156). Dine-in does not. The channel is
	// set directly here, as other tests do, to stand in for an online order.
	pickup := sell("")
	if _, err := pool.Exec(ctx, `UPDATE orders SET channel = 'online_pickup' WHERE id = $1 AND workspace_id = $2`, pickup.ID, ws.ID); err != nil {
		t.Fatal(err)
	}
	neighborPickup := func() domain.Order {
		o, err := orders.CreateSale(ctx, domain.Order{
			WorkspaceID: neighbor.ID, WalkIn: true, OrderDate: day, CreatedBy: domain.User{ID: neighbor.CreatedBy}, Status: domain.OrderStatusOpen,
			Items: []domain.OrderItem{{ProductID: neighborProduct.ID, Quantity: 1}},
		}, []domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, neighbor.CreatedBy, day)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}()
	if _, err := pool.Exec(ctx, `UPDATE orders SET channel = 'online_pickup' WHERE id = $1 AND workspace_id = $2`, neighborPickup.ID, neighbor.ID); err != nil {
		t.Fatal(err)
	}
	ids := func(os []domain.Order) map[int]bool {
		m := map[int]bool{}
		for _, o := range os {
			m[o.ID] = true
		}
		return m
	}
	got := ids(find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceTakeaway}))
	if len(got) != 2 || !got[takeaway.ID] || !got[pickup.ID] {
		t.Fatalf("takeaway filter should include online pickup: %v", got)
	}
	if got := find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceDineIn}); len(got) != 1 || got[0].ID != dineIn.ID {
		t.Fatalf("dine-in filter must not include online pickup: %+v", got)
	}
	if got := find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceTakeaway, Channel: domain.OrderChannelOnlinePickup}); len(got) != 1 || got[0].ID != pickup.ID || got[0].Service != "" {
		t.Fatalf("takeaway + online pickup: %+v", got)
	}
	if got := find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceTakeaway, Channel: domain.OrderChannelCounter}); len(got) != 1 || got[0].ID != takeaway.ID {
		t.Fatalf("takeaway + counter: %+v", got)
	}
	// The stored value is untouched.
	if o, err := orders.Get(ctx, ws.ID, pickup.ID); err != nil || o.Service != "" || o.Channel != domain.OrderChannelOnlinePickup {
		t.Fatalf("online pickup order changed: %+v %v", o, err)
	}
	// The neighbor's online pickup order never shows in this business's
	// results, and this business's never in theirs.
	if ids(find(ws.ID, domain.OrderSearch{Service: domain.OrderServiceTakeaway}))[neighborPickup.ID] {
		t.Fatal("takeaway filter leaked another business's pickup order")
	}
	if got := find(neighbor.ID, domain.OrderSearch{Service: domain.OrderServiceTakeaway}); len(got) != 1 || got[0].ID != neighborPickup.ID {
		t.Fatalf("neighbor takeaway filter: %+v", got)
	}

	// Another business cannot read or filter these orders by service.
	for _, service := range []string{"", domain.OrderServiceDineIn, domain.OrderServiceTakeaway} {
		for _, o := range find(neighbor.ID, domain.OrderSearch{Service: service}) {
			if o.ID != neighborPickup.ID {
				t.Fatalf("neighbor filter %q saw another business's order %d", service, o.ID)
			}
		}
	}
	if _, err := orders.Get(ctx, neighbor.ID, dineIn.ID); err == nil {
		t.Fatal("neighbor read another business's order")
	}
}
