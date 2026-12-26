package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A dish that lists tracked ingredients takes them from stock and posts what
// they cost, once, on every path; a dish that lists none stays an estimate the
// books never see (#1529).
func TestDishIngredients(t *testing.T) {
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
	ws, other := newWorkspace(t, ctx, pool, "dish@example.test"), newWorkspace(t, ctx, pool, "other@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0`); err != nil {
		t.Fatal(err)
	}
	repos := New(pool)
	actor := domain.User{ID: ws.CreatedBy}
	products, orders, lists := NewProductRepository(repos), NewOrderRepository(repos), NewDishIngredientRepository(repos)
	add := func(workspace int, p domain.Product) int {
		t.Helper()
		p.WorkspaceID, p.Unit, p.Status = workspace, "each", domain.ProductStatusActive
		made, err := products.Create(ctx, p, actor)
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	meal := add(ws.ID, domain.Product{SKU: "MEAL", Name: "Two piece meal", Price: 10, Cost: 9, MadeToOrder: true})
	soup := add(ws.ID, domain.Product{SKU: "SOUP", Name: "Soup", Price: 5, Cost: 2, MadeToOrder: true})
	piece := add(ws.ID, domain.Product{SKU: "PIECE", Name: "Chicken piece", Price: 3, Cost: 1.10, StockQuantity: 10})
	can := add(ws.ID, domain.Product{SKU: "CAN", Name: "Cola", Price: 2, Cost: 0.50, StockQuantity: 10})
	free := add(ws.ID, domain.Product{SKU: "FREE", Name: "No cost", Price: 1, StockQuantity: 5})
	theirs := add(other.ID, domain.Product{SKU: "THEIRS", Name: "Theirs", Price: 1, Cost: 1, StockQuantity: 5})
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)

	set := func(dish, ingredient, units int) {
		t.Helper()
		if err := lists.Set(ctx, ws.ID, dish, ingredient, units, actor); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		ws, dish, ingredient int
		want                 error
	}{
		"another business's product": {ws.ID, meal, theirs, ErrIngredientUnusable},
		"another business's dish":    {other.ID, meal, theirs, ErrNotFound},
		"itself":                     {ws.ID, meal, meal, ErrIngredientUnusable},
		"another dish":               {ws.ID, meal, soup, ErrIngredientUnusable},
		"no cost":                    {ws.ID, meal, free, ErrIngredientNoCost},
		"a stocked product":          {ws.ID, can, piece, ErrNotDish},
	} {
		if err := lists.Set(ctx, c.ws, c.dish, c.ingredient, 1, actor); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	set(meal, piece, 2)
	set(meal, can, 1)
	if theirList, err := lists.List(ctx, other.ID, meal); err != nil || len(theirList) != 0 {
		t.Errorf("another business reads the list: %v %v", theirList, err)
	}
	for text, want := range map[string]int{"piece": 0, "soup": 0, "theirs": 0, "no cost": 1, "%": 0} {
		if found, err := lists.Find(ctx, ws.ID, meal, text); err != nil || len(found) != want {
			t.Errorf("find %q: %+v %v, want %d", text, found, err, want)
		}
	}

	balance := func(code string) int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l
			JOIN accounting_accounts a ON a.id = l.account_id JOIN accounting_journals j ON j.id = l.journal_id
			WHERE a.workspace_id = $1 AND a.code = $2 AND j.posted`, ws.ID, code).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	stock := func(id int) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// check compares sales, inventory, cost of goods and write-downs in the
	// books, the stock of pieces and cans, and the profit report's cost and the
	// parts of it the books don't hold: estimates, and units beyond the count.
	check := func(when string, sales, cogs int64, pieces, cans int, cost, estimated, uncounted int64) {
		t.Helper()
		if s, i, c, d := -balance("4090"), balance("1160"), balance("5100"), balance("5190"); s != sales || i != -cogs || c != cogs || d != 0 {
			t.Errorf("%s: sales %d inventory %d cost %d damaged %d, want sales %d cost %d", when, s, i, c, d, sales, cogs)
		}
		if p, c := stock(piece), stock(can); p != pieces || c != cans {
			t.Errorf("%s: %d pieces and %d cans, want %d and %d", when, p, c, pieces, cans)
		}
		p, err := readProfit(ctx, pool, ws.ID, day, day)
		if err != nil {
			t.Fatal(err)
		}
		if p.RevenueCents != sales || p.KnownCostCents != cost || p.EstimatedCostCents != estimated || p.UncountedCostCents != uncounted || p.MissingOrders+p.MissingReversals != 0 {
			t.Errorf("%s: report %+v, want revenue %d cost %d estimated %d uncounted %d", when, p, sales, cost, estimated, uncounted)
		}
		if found, err := InventoryDiscrepancies(ctx, pool, ws.ID); err != nil || len(found) != 0 {
			t.Errorf("%s: stock and its movements disagree: %+v %v", when, found, err)
		}
		// The products report (#1653) costs each dish the same way.
		report, err := NewReportRepository(repos).ProductReport(ctx, ws.ID, day, day, "")
		if err != nil {
			t.Fatal(err)
		}
		if report.Total.CostCents != cost || !report.Total.CostKnown || report.Total.SalesCents != sales {
			t.Errorf("%s: products report %+v, want sales %d cost %d", when, report.Total, sales, cost)
		}
		// Only the soup's cost is the owner's estimate: the meal is costed by
		// its ingredients (#1158 review), the can is stock.
		for _, r := range report.Rows {
			if r.MadeToOrder != (r.ProductID == soup) {
				t.Errorf("%s: %s flagged as an estimate: %v", when, r.Name, r.MadeToOrder)
			}
		}
	}
	sell := func(paid float64, items ...domain.OrderItem) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen, Items: items},
			[]domain.InvoicePayment{{Amount: paid, Method: domain.PayCash}}, actor.ID, day)
		if err != nil {
			t.Fatal(err)
		}
		full, err := orders.Get(ctx, ws.ID, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		return full
	}
	reverse := func(o domain.Order, r domain.SaleReversal) {
		t.Helper()
		r.Date, r.Reason, r.Quote = day, "Test", true
		quote, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Quote, r.Confirmation = false, quote.Confirmation
		for range 2 { // a second tap changes nothing
			if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Two meals ($2.70 of ingredients each), one soup (estimate $2.00) and one
	// can sold on its own ($0.50). The meal's own cost of $9.00 is not used.
	first := sell(27, domain.OrderItem{ProductID: meal, Quantity: 2}, domain.OrderItem{ProductID: soup, Quantity: 1}, domain.OrderItem{ProductID: can, Quantity: 1})
	check("sale", 2700, 590, 6, 7, 790, 200, 0)

	// A new recipe and a new cost change nothing already sold.
	set(meal, piece, 3)
	if _, err := pool.Exec(ctx, `UPDATE products SET cost = 2 WHERE id = $1`, piece); err != nil {
		t.Fatal(err)
	}
	check("recipe changed", 2700, 590, 6, 7, 790, 200, 0)

	// One refunded meal was still cooked: its food stays used and booked.
	reverse(first, domain.SaleReversal{Token: "dish-refund-token", Kind: domain.SaleRefund,
		Items: map[int]domain.ReturnItem{first.Items[0].ID: {Quantity: 1, Restock: true}}})
	check("refund", 1700, 590, 6, 7, 790, 200, 0)

	// Three pieces a meal and six left: two meals fit. The third sells too,
	// and its three pieces take no stock and no booked cost.
	short := sell(30, domain.OrderItem{ProductID: meal, Quantity: 3})
	check("short", 4700, 590+3*50+6*200, 0, 4, 790+3*50+9*200, 200, 3*200)
	if list, err := lists.List(ctx, ws.ID, meal); err != nil || len(list) != 2 || list[0].Uncounted != 3 || list[1].Uncounted != 0 {
		t.Errorf("the owner isn't told what the count lacked: %+v %v", list, err)
	}

	// Voiding it puts back exactly the six it took, at the cost it posted.
	reverse(short, domain.SaleReversal{Token: "dish-void-token", Kind: domain.SaleVoid})
	check("void", 1700, 590, 6, 7, 790, 200, 0)

	// An open order takes its ingredients at once and gives them back when it
	// is cancelled; the books hear of it only when it is invoiced.
	open, err := orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: meal, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	check("open order", 1700, 590, 3, 6, 790, 200, 0)
	if err := orders.SetStatus(ctx, ws.ID, open.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatal(err)
	}
	check("cancelled", 1700, 590, 6, 7, 790, 200, 0)

	// The same dish on two lines, voided after its setting changed: what the
	// lines took comes back, whatever the product is now.
	twice := sell(20, domain.OrderItem{ProductID: meal, Quantity: 1}, domain.OrderItem{ProductID: meal, Quantity: 1})
	check("two lines", 3700, 590+2*50+6*200, 0, 5, 790+2*50+6*200, 200, 0)
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = true WHERE id = $1`, meal); err != nil {
		t.Fatal(err)
	}
	reverse(twice, domain.SaleReversal{Token: "dish-twice-token", Kind: domain.SaleVoid})
	check("two lines voided", 1700, 590, 6, 7, 790, 200, 0)

	// A dish turned into a stocked product is sold from its own stock, never
	// both ways.
	if _, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: meal, Quantity: 1}}}, []domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, actor.ID, day); err == nil {
		t.Error("a stocked product with no stock was sold")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = false WHERE id = $1`, meal); err != nil {
		t.Fatal(err)
	}

	// An ingredient whose cost was cleared leaves stock, and the report says
	// the cost isn't known instead of showing too little.
	if _, err := pool.Exec(ctx, `UPDATE products SET cost = 0 WHERE id = $1`, can); err != nil {
		t.Fatal(err)
	}
	unknown := sell(10, domain.OrderItem{ProductID: meal, Quantity: 1})
	if p, err := readProfit(ctx, pool, ws.ID, day, day); err != nil || p.MissingOrders != 1 {
		t.Errorf("unknown ingredient cost: %+v %v", p, err)
	}
	// The owner is sent to the ingredient, not to the dish, which has a cost.
	if list, _, err := readMissingCostProducts(ctx, pool, ws.ID, day, day); err != nil || len(list) != 1 || list[0].ProductID != can || list[0].CostNow {
		t.Errorf("missing cost: %+v %v", list, err)
	}
	reverse(unknown, domain.SaleReversal{Token: "dish-unknown-token", Kind: domain.SaleVoid})
	if p, c, g := stock(piece), stock(can), balance("5100"); p != 6 || c != 7 || g != 590 {
		t.Errorf("after that void: %d pieces, %d cans, cost %d", p, c, g)
	}

	// Sales at the same moment, some with the lines the other way round: nothing is taken twice and nothing deadlocks.
	set(meal, can, 0)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			items := []domain.OrderItem{{ProductID: meal, Quantity: 1}, {ProductID: soup, Quantity: 1}}
			if i%2 == 1 {
				items = []domain.OrderItem{{ProductID: soup, Quantity: 1}, {ProductID: meal, Quantity: 1}}
			}
			if _, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen, Items: items},
				[]domain.InvoicePayment{{Amount: 15, Method: domain.PayCash}}, actor.ID, day); err != nil {
				t.Errorf("sale %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if p, g := stock(piece), balance("5100"); p != 0 || g != 590+6*200 {
		t.Errorf("eight at once: %d pieces left, cost %d, want 0 and %d", p, g, 590+6*200)
	}
	if found, err := InventoryDiscrepancies(ctx, pool, ws.ID); err != nil || len(found) != 0 {
		t.Errorf("eight at once: %+v %v", found, err)
	}
}

// An online pickup order with a dish that lists ingredients: they leave stock
// when it is placed, their cost is booked with the invoice and comes out when
// that is voided, a later invoice books it again, and declining puts them back.
func TestDishIngredientsInvoicedOrder(t *testing.T) {
	f := newPOSFixture(t, "dish-invoice")
	ctx := context.Background()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, f.ws.CreatedBy, 0); err != nil {
		t.Fatal(err)
	}
	slug := "dish-" + suffix
	if err := SaveStorefront(ctx, f.pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Dish", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var dish int
	if err := f.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, status, track_stock, online_published, online_pickup, online_price)
		VALUES ($1, 'BOX', 'Wing box', 5, 4, 'active', false, true, true, 5) RETURNING id`, f.ws.ID).Scan(&dish); err != nil {
		t.Fatal(err)
	}
	wing := f.product(t, f.ws, "WING", 1, 0.35)
	if err := NewDishIngredientRepository(f.repos).Set(ctx, f.ws.ID, dish, wing.ID, 6, f.actor); err != nil {
		t.Fatal(err)
	}
	wings := func(when string, want int) {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, wing.ID).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d wings %v, want %d", when, n, err, want)
		}
	}
	place := func(n int) domain.Order {
		t.Helper()
		o, err := CreateGuestPickup(ctx, f.pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee",
			Email: "ana-" + suffix + "@example.test", Phone: "555-0100", Token: fmt.Sprintf("dish-order-token-%s-%03d", suffix, n),
			ExpectedCents: 1000, UnitPrices: []int64{500}, Items: []domain.OrderItem{{ProductID: dish, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	invoices := NewInvoiceRepository(f.repos)
	books := f.codeBalances(t, f.ws.ID)

	// Two boxes: 12 wings at $0.35 is $4.20. The dish's own $4.00 isn't used.
	o := place(1)
	wings("placed", 88)
	books = f.wantDelta(t, f.ws.ID, books, nil, "placed")
	sale := map[string]int64{"4090": 1000, "1150": 1000, "5100": 420, "1160": -420}
	back := map[string]int64{"4090": -1000, "1150": -1000, "5100": -420, "1160": 420}
	inv, err := invoices.Create(ctx, f.ws.ID, o.ID, today, today)
	if err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, sale, "invoiced")
	if err := invoices.SetStatus(ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, today); err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, back, "invoice voided")
	wings("invoice voided", 88)

	declined := place(2)
	wings("second placed", 76)
	if _, err := NewPickupWorkflowRepository(f.repos).Transition(ctx, f.ws.ID, declined.ID,
		PickupAction{Action: "decline", Version: 0, EventKey: "dish-decline-" + suffix, Reason: "Kitchen closed", Actor: f.actor}); err != nil {
		t.Fatal(err)
	}
	wings("declined", 88)
	f.wantDelta(t, f.ws.ID, books, nil, "declined")

	found, _, err := NewPickupWorkflowRepository(f.repos).PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil || len(found) != 0 {
		t.Errorf("pickup review: %+v %v", found, err)
	}
}
