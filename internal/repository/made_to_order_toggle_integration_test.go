package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// setMadeToOrder switches a product the way the product page does.
// Set in the database: the app refuses it while units are on hand (#1433),
// but a return has to be right for any product that was switched before.
func (f posFixture) setMadeToOrder(t *testing.T, id int, on bool) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE products SET track_stock = NOT $3::boolean, updated_at = NOW() WHERE workspace_id = $1 AND id = $2`, f.ws.ID, id, on); err != nil {
		t.Fatal(err)
	}
}

func (f posFixture) zeroTax(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
}

// A cancel or refund gives back exactly what the sale took, whatever the
// product's made-to-order setting is by then (review of #1161): a dish that
// took nothing gives nothing back after tracking is turned on, and a tracked
// item gives its units back after tracking is turned off.
func TestMadeToOrderToggledBetweenSaleAndReturn(t *testing.T) {
	f := newPOSFixture(t, "mto-toggle")
	f.zeroTax(t)
	ctx := context.Background()
	products := NewProductRepository(f.repos)
	product := func(t *testing.T, madeToOrder bool) int {
		t.Helper()
		p := domain.Product{WorkspaceID: f.ws.ID, SKU: fmt.Sprintf("TOG-%d", time.Now().UnixNano()), Name: "Toggled item", Unit: "each",
			Price: 10, Cost: 3, StockQuantity: 5, Status: domain.ProductStatusActive, MadeToOrder: madeToOrder}
		p, err := products.Create(ctx, p, f.actor)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	check := func(t *testing.T, when string, id, stock, movements int) {
		t.Helper()
		gotStock := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, id)
		gotMoves := f.count(t, `SELECT count(*) FROM stock_movements WHERE product_id = $1`, id)
		if gotStock != stock || gotMoves != movements {
			t.Fatalf("%s: stock %d with %d movements, want %d with %d", when, gotStock, gotMoves, stock, movements)
		}
	}
	// sell makes the order how it will be given back: an open order to
	// cancel, or a paid counter sale to refund or void. give gives it back.
	sell := func(t *testing.T, how string, items ...domain.OrderItem) int {
		t.Helper()
		o := domain.Order{WorkspaceID: f.ws.ID, WalkIn: true, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, Items: items}
		var err error
		if how == "cancel" {
			o, err = f.orders.Create(ctx, o)
		} else {
			total := 0
			for _, it := range items {
				total += 10 * it.Quantity
			}
			o, err = f.orders.CreateSale(ctx, o, []domain.InvoicePayment{{Amount: float64(total), Method: domain.PayCash}}, f.actor.ID, f.day)
		}
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	give := func(t *testing.T, how string, orderID int) {
		t.Helper()
		if how == "cancel" {
			if err := f.orders.SetStatus(ctx, f.ws.ID, orderID, domain.OrderStatusCancelled); err != nil {
				t.Fatal(err)
			}
			return
		}
		request := domain.SaleReversal{Token: fmt.Sprintf("tog-%d", time.Now().UnixNano()), Kind: domain.SaleVoid, Date: f.day, Reason: "Customer return", Quote: true}
		if how != "void" {
			o, err := f.orders.Get(ctx, f.ws.ID, orderID)
			if err != nil {
				t.Fatal(err)
			}
			request.Kind, request.Items = domain.SaleRefund, map[int]domain.ReturnItem{}
			for _, it := range o.Items {
				request.Items[it.ID] = domain.ReturnItem{Quantity: it.Quantity, Restock: how == "refund"}
			}
		}
		quote, err := f.orders.ReverseSale(ctx, f.ws.ID, orderID, f.actor, request)
		if err != nil {
			t.Fatal(err)
		}
		request.Quote, request.Confirmation = false, quote.Confirmation
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, orderID, f.actor, request); err != nil {
			t.Fatal(err)
		}
	}

	for _, how := range []string{"cancel", "refund", "void"} {
		t.Run(how+" after tracking is turned on", func(t *testing.T) {
			dish := product(t, true)
			id := sell(t, how, domain.OrderItem{ProductID: dish, Quantity: 4})
			f.setMadeToOrder(t, dish, false)
			give(t, how, id)
			check(t, "nothing was taken, so nothing comes back", dish, 0, 0)
		})
		t.Run(how+" after tracking is turned off", func(t *testing.T) {
			can := product(t, false)
			id := sell(t, how, domain.OrderItem{ProductID: can, Quantity: 2})
			check(t, "sale", can, 3, 2)
			f.setMadeToOrder(t, can, true)
			give(t, how, id)
			check(t, "the two sold units come back", can, 5, 3)
		})
		t.Run(how+" after both changed on one order", func(t *testing.T) {
			dish, can := product(t, true), product(t, false)
			id := sell(t, how, domain.OrderItem{ProductID: dish, Quantity: 1}, domain.OrderItem{ProductID: can, Quantity: 2})
			f.setMadeToOrder(t, dish, false)
			f.setMadeToOrder(t, can, true)
			give(t, how, id)
			check(t, "dish", dish, 0, 0)
			check(t, "can", can, 5, 3)
		})
	}
	t.Run("a refund that is not restocked returns nothing", func(t *testing.T) {
		can := product(t, false)
		id := sell(t, "damaged", domain.OrderItem{ProductID: can, Quantity: 2})
		f.setMadeToOrder(t, can, true)
		give(t, "damaged", id)
		check(t, "damaged refund", can, 3, 2)
	})

	// Stock still equals the sum of its movements for every product.
	found, err := InventoryDiscrepancies(ctx, f.pool, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("inventory discrepancies after the toggles: %+v", found)
	}
}

// A product counted while tracked, then switched to made to order, is left
// alone when the count is posted; the other counted products still post.
func TestStockCountSkipsProductSwitchedToMadeToOrder(t *testing.T) {
	f := newPOSFixture(t, "mto-count")
	ctx := context.Background()
	dish, can := f.product(t, f.ws, "MTO-DISH", 10, 3), f.product(t, f.ws, "MTO-CAN", 2, 1)
	id, err := CreateStockCount(ctx, f.pool, f.ws.ID, map[int]int{dish.ID: 40, can.ID: 90}, "", fmt.Sprintf("mto-count-%d", time.Now().UnixNano()), -1, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	f.setMadeToOrder(t, dish.ID, true)
	if err := PostStockCount(ctx, f.pool, f.ws.ID, id, nil, f.actor); err != nil {
		t.Fatal(err)
	}
	stock := `SELECT stock_quantity FROM products WHERE id = $1`
	if d, c := f.count(t, stock, dish.ID), f.count(t, stock, can.ID); d != 100 || c != 90 {
		t.Fatalf("after posting: made-to-order %d (want 100), tracked %d (want 90)", d, c)
	}
	if n := f.count(t, `SELECT count(*) FROM stock_count_lines WHERE count_id = $1 AND product_id = $2 AND applied_change = 0 AND movement_id IS NULL`, id, dish.ID); n != 1 {
		t.Fatal("the made-to-order line should record no change and no movement")
	}
}

// The product's own page agrees with the catalog about availability, for
// made-to-order, tracked and quote-only items (review of #1161). The pickup
// order check does not report made-to-order lines as stock not taken.
func TestMadeToOrderDirectLinkAndPickupCheck(t *testing.T) {
	f := newPOSFixture(t, "mto-link")
	f.zeroTax(t)
	ctx := context.Background()
	slug := fmt.Sprintf("mto-%d", time.Now().UnixNano())
	if err := SaveStorefront(ctx, f.pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Kitchen", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	products := NewProductRepository(f.repos)
	publish := func(sku string, stock int, madeToOrder, quote bool) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: sku, Name: sku, Unit: "each", Price: 10,
			StockQuantity: stock, Status: domain.ProductStatusActive, MadeToOrder: madeToOrder}, f.actor)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = NOT $2::boolean, online_inquiry = $2,
			online_price = CASE WHEN $2 THEN 0 ELSE 10 END WHERE id = $1`, p.ID, quote); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	dish := publish("DISH", 0, true, false)
	soldOut := publish("SOLD-OUT", 0, false, false)
	can := publish("CAN", 5, false, false)
	quote := publish("QUOTE", 0, false, true)
	store, err := PublicStorefront(ctx, f.pool, slug)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := PublicCatalog(ctx, f.pool, store, 0)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[int]PublicProduct{}
	for _, p := range catalog {
		listed[p.ID] = p
	}
	for _, want := range []struct {
		id               int
		inStock, inquiry bool
	}{{dish, true, false}, {soldOut, false, false}, {can, true, false}, {quote, false, true}} {
		p, err := PublicProductByID(ctx, f.pool, store, want.id)
		if err != nil {
			t.Fatal(err)
		}
		if p.InStock != want.inStock || p.Inquiry != want.inquiry || p.Pickup == want.inquiry {
			t.Errorf("%s direct link: in stock %v, quote %v, pickup %v; want in stock %v, quote %v", p.Name, p.InStock, p.Inquiry, p.Pickup, want.inStock, want.inquiry)
		}
		if l, ok := listed[want.id]; !ok || l.InStock != p.InStock || l.Inquiry != p.Inquiry {
			t.Errorf("%s: the catalog and the direct link disagree: %+v and %+v", p.Name, l, p)
		}
	}

	pickup := func(id int, tag string) int {
		t.Helper()
		o, err := CreateGuestPickup(ctx, f.pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("mto-pickup-check-token-%s-%d", tag, time.Now().UnixNano()), ExpectedCents: 2000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: id, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	workflow := NewPickupWorkflowRepository(f.repos)
	clean := func(when string) {
		t.Helper()
		found, _, err := workflow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 0 {
			t.Fatalf("%s: %+v", when, found)
		}
	}
	dishOrder, canOrder := pickup(dish, "dish"), pickup(can, "can")
	clean("open pickup orders")
	// Switch both, then decline both: each gives back only what it took.
	f.setMadeToOrder(t, dish, false)
	f.setMadeToOrder(t, can, true)
	for _, id := range []int{dishOrder, canOrder} {
		if _, err := workflow.Transition(ctx, f.ws.ID, id, PickupAction{Action: "decline", Version: 0,
			EventKey: fmt.Sprintf("mto-decline-key-%d", id), Reason: "Kitchen closed", Actor: f.actor}); err != nil {
			t.Fatal(err)
		}
	}
	stock := `SELECT stock_quantity FROM products WHERE id = $1`
	if d, c := f.count(t, stock, dish), f.count(t, stock, can); d != 0 || c != 5 {
		t.Fatalf("after declining: dish %d (want 0), can %d (want 5)", d, c)
	}
	clean("declined pickup orders")
}
