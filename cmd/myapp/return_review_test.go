package main

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// #447: partial returns across mixed pack sizes, a damaged item, an
// over-return after an earlier partial return, and a duplicate submission.
func TestPartialReturnsAcrossPacksAndDamage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_returns")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	acct := newAccount(t, ctx, pool, "returns-owner@example.com")
	acct.Role = domain.RoleOwner
	owner := acct.User
	ws := acct.Workspace.ID

	soda, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "R-SODA", Name: "Soda", Price: 1.50, StockQuantity: 24})
	if err != nil {
		t.Fatal(err)
	}
	pack, err := products.SavePack(ctx, ws, soda.ID, services.PackInput{Name: "6-pack", Units: 6, Price: 8.00, SKU: "R-SODA-6", Active: true}, acct.User, true)
	if err != nil {
		t.Fatal(err)
	}

	// One 6-pack and two single cans, paid in full: $8.00 + 2 × $1.50 = $11.00.
	if _, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, Items: []domain.OrderItem{
		{ProductID: soda.ID, PackID: pack.ID, Quantity: 1},
		{ProductID: soda.ID, Quantity: 2},
	}}, services.SaleInput{Payments: []services.PaymentInput{{Amount: 11, Method: domain.PayCash}}, Tendered: 11}, owner); err != nil {
		t.Fatalf("sale: %v", err)
	}
	sales, err := orders.ListOrders(ctx, ws)
	if err != nil || len(sales) != 1 {
		t.Fatalf("orders: %d, %v", len(sales), err)
	}
	stored, err := orders.GetOrder(ctx, ws, sales[0].ID)
	if err != nil || len(stored.Items) != 2 {
		t.Fatalf("stored sale: %+v, %v", stored, err)
	}
	packLine, canLine := stored.Items[0].ID, stored.Items[1].ID
	if got := returnStock(t, ctx, products, ws, soda.ID); got != 16 {
		t.Fatalf("stock after the sale = %d, want 16", got)
	}

	// Return the pack (restock) and one can (damaged, not restocked).
	review := func(items map[int]domain.ReturnItem, token string) domain.SaleReversal {
		return domain.SaleReversal{Kind: domain.SaleRefund, Token: token, Reason: "Partial return", Items: items}
	}
	request := review(map[int]domain.ReturnItem{packLine: {Quantity: 1, Restock: true}, canLine: {Quantity: 1, Restock: false}}, "partial-1")
	quote := request
	quote.Quote = true
	preview, err := orders.ReverseSale(ctx, ws, sales[0].ID, owner, quote)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if preview.NetCents != 950 {
		t.Fatalf("refund for a pack and a damaged can = %d cents, want 950", preview.NetCents)
	}
	request.Confirmation = preview.Confirmation
	if _, err := orders.ReverseSale(ctx, ws, sales[0].ID, owner, request); err != nil {
		t.Fatalf("record: %v", err)
	}
	// Only the pack went back: 16 + 6 = 22. The damaged can did not.
	if got := returnStock(t, ctx, products, ws, soda.ID); got != 22 {
		t.Fatalf("stock after the partial return = %d, want 22", got)
	}
	// A duplicate submission of the same return changes nothing.
	if _, err := orders.ReverseSale(ctx, ws, sales[0].ID, owner, request); err != nil {
		t.Fatalf("duplicate: %v", err)
	}
	if got := returnStock(t, ctx, products, ws, soda.ID); got != 22 {
		t.Fatalf("duplicate changed stock to %d", got)
	}
	// The recorded return reads back with what went back to stock.
	reloaded, err := orders.GetOrder(ctx, ws, sales[0].ID)
	if err != nil || len(reloaded.Reversals) != 1 {
		t.Fatalf("reloaded: %+v, %v", reloaded.Reversals, err)
	}
	lines := reloaded.Reversals[0].Lines
	if len(lines) != 2 ||
		lines[0] != (domain.ReversalLine{ProductID: soda.ID, Name: stored.Items[0].Name, Quantity: 1, Restocked: true}) ||
		lines[1] != (domain.ReversalLine{ProductID: soda.ID, Name: stored.Items[1].Name, Quantity: 1, Restocked: false}) {
		t.Fatalf("recorded return lines = %+v", lines)
	}

	// After that partial return only one can is left to return, so
	// returning two is refused rather than refunding more than was paid.
	over := review(map[int]domain.ReturnItem{canLine: {Quantity: 2, Restock: true}}, "over-1")
	over.Quote = true
	if _, err := orders.ReverseSale(ctx, ws, sales[0].ID, owner, over); !errors.Is(err, repository.ErrInvalidReversal) {
		t.Fatalf("over-return: %v", err)
	}
	if got := returnStock(t, ctx, products, ws, soda.ID); got != 22 {
		t.Fatalf("a refused return changed stock to %d", got)
	}
}

func returnStock(t *testing.T, ctx context.Context, products *services.ProductService, ws, id int) int {
	t.Helper()
	p, err := products.GetProduct(ctx, ws, id)
	if err != nil {
		t.Fatal(err)
	}
	return p.StockQuantity
}
