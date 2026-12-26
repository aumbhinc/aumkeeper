package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The founder's rules for made-to-order food (#1161, 23 Dec 2026): a dish's
// cost is an estimate for reports. The books take no cost of goods and no
// inventory for it, on the sale or on any way back, while retail goods in the
// same basket post as before.
func TestMadeToOrderBooks(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "books@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	repos := New(pool)
	actor := domain.User{ID: ws.CreatedBy}
	products, orders := NewProductRepository(repos), NewOrderRepository(repos)
	add := func(p domain.Product) int {
		t.Helper()
		p.WorkspaceID, p.Unit, p.Status = ws.ID, "each", domain.ProductStatusActive
		made, err := products.Create(ctx, p, actor)
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	dish := add(domain.Product{SKU: "MEAL", Name: "Chicken meal", Price: 10, Cost: 3, MadeToOrder: true})
	can := add(domain.Product{SKU: "CAN", Name: "Cola", Price: 2, Cost: 1, StockQuantity: 10})
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)

	// balance is an account's debits less credits, in cents.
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
	check := func(when string, cash, sales, inventory, cogs, damaged int64) {
		t.Helper()
		for _, c := range []struct {
			code string
			want int64
		}{{"1100", cash}, {"4090", sales}, {"1160", inventory}, {"5100", cogs}, {"5190", damaged}} {
			if got := balance(c.code); got != c.want {
				t.Errorf("%s: account %s is %d, want %d", when, c.code, got, c.want)
			}
		}
	}
	estimate := func(when string, revenue, cost, estimated int64) {
		t.Helper()
		p, err := readProfit(ctx, pool, ws.ID, day, day)
		if err != nil {
			t.Fatal(err)
		}
		if p.RevenueCents != revenue || p.KnownCostCents != cost || p.EstimatedCostCents != estimated || p.MissingOrders+p.MissingReversals != 0 {
			t.Errorf("%s: %+v, want revenue %d cost %d estimated %d", when, p, revenue, cost, estimated)
		}
	}
	sell := func(discount float64, paid float64) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen, OrderDiscount: domain.Discount{Amount: discount},
			Items: []domain.OrderItem{{ProductID: dish, Quantity: 2}, {ProductID: can, Quantity: 2}}},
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
		if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r); err != nil {
			t.Fatal(err)
		}
	}

	// Two meals and two cans, $24 less $2.40: only the cans cost the books.
	first := sell(2.40, 21.60)
	check("sale", 2160, -2160, -200, 200, 0)
	estimate("sale", 2160, 800, 600)

	// One meal and one can come back. The can returns to stock and the
	// meal's food is gone, so its estimate stays spent.
	reverse(first, domain.SaleReversal{Token: "books-refund-token", Kind: domain.SaleRefund,
		Items: map[int]domain.ReturnItem{first.Items[0].ID: {Quantity: 1, Restock: true}, first.Items[1].ID: {Quantity: 1, Restock: true}}})
	check("refund", 1080, -1080, -100, 100, 0)
	estimate("refund", 1080, 700, 600)

	// The other two come back unfit to sell: only the can is a loss of stock.
	reverse(first, domain.SaleReversal{Token: "books-damaged-token", Kind: domain.SaleRefund,
		Items: map[int]domain.ReturnItem{first.Items[0].ID: {Quantity: 1}, first.Items[1].ID: {Quantity: 1}}})
	check("damaged refund", 0, 0, -100, 0, 100)
	estimate("damaged refund", 0, 700, 600)

	// A sale rung up by mistake leaves nothing behind.
	reverse(sell(0, 24), domain.SaleReversal{Token: "books-void-token", Kind: domain.SaleVoid})
	check("void", 0, 0, -100, 0, 100)
	estimate("void", 0, 700, 600)

	var stock, dishStock int
	if err := pool.QueryRow(ctx, `SELECT (SELECT stock_quantity FROM products WHERE id = $1), (SELECT stock_quantity FROM products WHERE id = $2)`, can, dish).Scan(&stock, &dishStock); err != nil || stock != 9 || dishStock != 0 {
		t.Errorf("stock: cans %d, meals %d, %v", stock, dishStock, err)
	}

	// An invoiced order follows the same rule, and so does voiding it.
	open, err := orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: dish, Quantity: 1}, {ProductID: can, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(repos)
	inv, err := invoices.Create(ctx, ws.ID, open.ID, day, day)
	if err != nil {
		t.Fatal(err)
	}
	if got := [2]int64{balance("1160"), balance("5100")}; got != [2]int64{-200, 100} {
		t.Errorf("invoice cost: %v", got)
	}
	if err := invoices.SetStatus(ctx, ws.ID, inv.ID, domain.InvoiceStatusVoid, day); err != nil {
		t.Fatal(err)
	}
	if got := [2]int64{balance("1160"), balance("5100")}; got != [2]int64{-100, 0} {
		t.Errorf("voided invoice cost: %v", got)
	}

	// Sold out for now: no counter sale, and a second tap changes nothing.
	for range 2 {
		if err := products.SetSoldOut(ctx, ws.ID, dish, true, actor); err != nil {
			t.Fatal(err)
		}
	}
	var short *ErrInsufficientStock
	_, err = orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen, Items: []domain.OrderItem{{ProductID: dish, Quantity: 1}}})
	if !errors.As(err, &short) || !short.SoldOut {
		t.Errorf("a sold-out dish was sold: %v", err)
	}
	if err := products.SetSoldOut(ctx, ws.ID, can, true, actor); !errors.Is(err, ErrNotFound) {
		t.Errorf("a stocked product was marked: %v", err)
	}
	if err := products.SetSoldOut(ctx, ws.ID+1, dish, false, actor); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business changed it: %v", err)
	}
	if err := products.SetSoldOut(ctx, ws.ID, dish, false, actor); err != nil {
		t.Fatal(err)
	}
	if p, err := products.Get(ctx, ws.ID, dish); err != nil || p.SoldOut || p.SellableStock() == 0 {
		t.Errorf("back on sale: %+v %v", p.SoldOut, err)
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM product_events WHERE product_id = $1 AND (summary = 'Marked sold out for now' OR summary = 'Back on sale')`, dish).Scan(&events); err != nil || events != 2 {
		t.Errorf("%d history lines, %v", events, err)
	}

	// A sale and a tap on Mark sold out at the same moment both finish (they
	// deadlocked before the review of 3f9b2f1e), and the sale either goes
	// through or says the dish is sold out.
	for n := range 60 {
		if err := products.SetSoldOut(ctx, ws.ID, dish, false, actor); err != nil {
			t.Fatal(err)
		}
		sale, tap := make(chan error), make(chan error)
		go func() {
			_, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
				Items: []domain.OrderItem{{ProductID: dish, Quantity: 1}}}, []domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, actor.ID, day)
			sale <- err
		}()
		go func() { tap <- products.SetSoldOut(ctx, ws.ID, dish, true, actor) }()
		saleErr, tapErr := <-sale, <-tap
		var out *ErrInsufficientStock
		if tapErr != nil || saleErr != nil && !(errors.As(saleErr, &out) && out.SoldOut) {
			t.Fatalf("round %d: sale %v, tap %v", n, saleErr, tapErr)
		}
	}
}

// A dish sold before its owner has put in an estimate leaves gross profit
// unknown and names the dish. Like a retail product's, that missing cost is
// history: an estimate entered later costs only the sales made after it
// (founder decision, 25 Dec 2026).
func TestMadeToOrderEstimateAddedLater(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "later@example.test")
	repos := New(pool)
	actor := domain.User{ID: ws.CreatedBy}
	products, orders := NewProductRepository(repos), NewOrderRepository(repos)
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	ids := map[string]int{}
	for _, p := range []domain.Product{{SKU: "D", Name: "Wings", Price: 10, MadeToOrder: true}, {SKU: "R", Name: "Gum", Price: 2, StockQuantity: 9}} {
		p.WorkspaceID, p.Unit, p.Status = ws.ID, "each", domain.ProductStatusActive
		made, err := products.Create(ctx, p, actor)
		if err != nil {
			t.Fatal(err)
		}
		ids[p.Name] = made.ID
	}
	sell := func(name string, price float64) int {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
			Items: []domain.OrderItem{{ProductID: ids[name], Quantity: 2}}}, []domain.InvoicePayment{{Amount: 2 * price, Method: domain.PayCash}}, actor.ID, day)
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	sell("Wings", 10)
	voided := domain.SaleReversal{Token: "later-void-token", Kind: domain.SaleVoid, Date: day, Reason: "Mistake", Quote: true}
	id := sell("Wings", 10)
	quote, err := orders.ReverseSale(ctx, ws.ID, id, actor, voided)
	if err != nil {
		t.Fatal(err)
	}
	voided.Quote, voided.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, id, actor, voided); err != nil {
		t.Fatal(err)
	}
	profit := func() ProfitSnapshot {
		t.Helper()
		p, err := readProfit(ctx, pool, ws.ID, day, day)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, known := profit().GrossProfit(); known {
		t.Error("profit is stated with no estimate for the dish")
	}
	if list, _, err := readMissingCostProducts(ctx, pool, ws.ID, day, day); err != nil || len(list) != 1 || list[0].Name != "Wings" {
		t.Errorf("missing: %+v %v", list, err)
	}
	set := func(name string, cost float64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE products SET cost = $2 WHERE id = $1`, ids[name], cost); err != nil {
			t.Fatal(err)
		}
	}
	// Founder decision, 25 Dec 2026: a sale keeps the cost recorded when it
	// was made, and an unknown cost stays flagged. An estimate entered later
	// costs the sales after it, never the ones before.
	set("Wings", 4)
	if p := profit(); p.KnownCostCents != 0 || p.EstimatedCostCents != 0 || p.MissingOrders != 2 || p.MissingReversals != 1 {
		t.Errorf("after the estimate, the earlier sales: %+v", p)
	}
	if list, _, err := readMissingCostProducts(ctx, pool, ws.ID, day, day); err != nil || len(list) != 1 || list[0].Name != "Wings" || !list[0].CostNow {
		t.Errorf("missing after the estimate: %+v %v", list, err)
	}
	s, err := products.Sales(ctx, ws.ID, ids["Wings"], day)
	if err != nil || s.CostCents != 0 || s.MissingCost == 0 || s.RevenueCents != 2000 {
		t.Errorf("the dish's own profit: %+v %v", s, err)
	}
	later := day.AddDate(0, 0, 1)
	o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, OrderDate: later, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: ids["Wings"], Quantity: 3}}}, []domain.InvoicePayment{{Amount: 30, Method: domain.PayCash}}, actor.ID, later)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := readProfit(ctx, pool, ws.ID, later, later); err != nil || p.KnownCostCents != 1200 || p.EstimatedCostCents != 1200 || p.MissingOrders != 0 {
		t.Errorf("a sale after the estimate (order %d): %+v %v", o.ID, p, err)
	}
	sell("Gum", 2)
	set("Gum", 1)
	if _, known := profit().GrossProfit(); known {
		t.Error("a retail product's missing cost was filled in after the fact")
	}
}
