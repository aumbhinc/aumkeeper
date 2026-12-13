package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// #433: barcodes, packs and stock agree from catalog setup through sale and
// return. Runs against a disposable PostgreSQL (TEST_DATABASE_URL).
func TestPackBarcodesSalesReturnsAndLastStock(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_packs")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	acct := newAccount(t, ctx, pool, "packs-owner@example.com")
	acct.Role = domain.RoleOwner
	owner := acct.User
	ws := acct.Workspace.ID

	// Catalog: a single can with a 6-pack that has its own barcode.
	soda, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "SODA", Name: "Soda", Barcodes: []string{"0111"}, Price: 1.50, StockQuantity: 24})
	if err != nil {
		t.Fatal(err)
	}
	pack, err := products.SavePack(ctx, ws, soda.ID, services.PackInput{
		Name: "6-pack", Units: 6, Price: 8.00, SKU: "SODA-6", Barcodes: []string{"0222"}, Active: true,
	}, acct.User, true)
	if err != nil {
		t.Fatal(err)
	}

	// Each barcode resolves to the item that owns it.
	if got, ok, err := products.LookupCode(ctx, ws, "0222"); err != nil || !ok || got.ProductID != soda.ID || got.PackID != pack.ID {
		t.Fatalf("pack barcode resolves to %+v (found %v, %v)", got, ok, err)
	}
	if got, ok, err := products.LookupCode(ctx, ws, "0111"); err != nil || !ok || got.PackID != 0 {
		t.Fatalf("can barcode resolves to %+v (found %v, %v)", got, ok, err)
	}
	// A barcode another item owns is refused, and the refusal names the owner.
	_, err = products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "LEMON", Name: "Lemonade", Barcodes: []string{"0222"}, Price: 2, StockQuantity: 5})
	var taken *services.CodeTakenError
	if !errors.As(err, &taken) || taken.ProductName != "Soda" {
		t.Fatalf("colliding barcode: %v", err)
	}

	// Sell one 6-pack: it takes six cans from stock and records the pack.
	sale, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, Items: []domain.OrderItem{
		{ProductID: soda.ID, PackID: pack.ID, Quantity: 1},
	}}, services.SaleInput{Payments: []services.PaymentInput{{Amount: 8.00, Method: domain.PayCash}}, Tendered: 8.00}, owner)
	if err != nil {
		t.Fatalf("pack sale: %v", err)
	}
	if got := stockOf(t, ctx, products, ws, soda.ID); got != 18 {
		t.Fatalf("stock after a 6-pack sale = %d, want 18", got)
	}

	// Return it as restockable: stock returns to 24, once, even if sent twice.
	stored, err := orders.GetOrder(ctx, ws, sale.ID)
	if err != nil || len(stored.Items) != 1 {
		t.Fatalf("stored sale: %+v, %v", stored, err)
	}
	item := stored.Items[0].ID
	request := domain.SaleReversal{
		Kind: domain.SaleRefund, Token: "pack-return-1", Reason: "Changed mind",
		Items: map[int]domain.ReturnItem{item: {Quantity: 1, Restock: true}},
	}
	quote := request
	quote.Quote = true
	preview, err := orders.ReverseSale(ctx, ws, sale.ID, owner, quote)
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	request.Confirmation = preview.Confirmation
	for i := 0; i < 2; i++ {
		if _, err := orders.ReverseSale(ctx, ws, sale.ID, owner, request); err != nil {
			t.Fatalf("record return (attempt %d): %v", i+1, err)
		}
	}
	if got := stockOf(t, ctx, products, ws, soda.ID); got != 24 {
		t.Fatalf("stock after restocking the return = %d, want 24", got)
	}
	// The history reconciles with stock: the entries sum to what is on the
	// shelf, and show the six cans out for the sale and back for the return.
	act, err := products.Activity(ctx, ws, soda, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var sum int
	seen := map[int]bool{}
	for _, m := range act.Movements {
		sum += m.Change
		seen[m.Change] = true
	}
	if sum != stockOf(t, ctx, products, ws, soda.ID) || !seen[-6] || !seen[6] {
		t.Fatalf("movement history sums to %d, changes %v; want stock 24 with -6 and +6 entries", sum, seen)
	}
	reloaded, err := orders.GetOrder(ctx, ws, sale.ID)
	if err != nil || len(reloaded.Reversals) != 1 || reloaded.Items[0].Reversed != 1 {
		t.Fatalf("return recorded %d times: %+v, %v", len(reloaded.Reversals), reloaded, err)
	}

	// The last 6-pack goes to one of several buyers at once: exactly one wins.
	last, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "LAST", Name: "Last jar", Price: 3, StockQuantity: 1})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, lost := 0, 0
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, Items: []domain.OrderItem{{ProductID: last.ID, Quantity: 1}}},
				services.SaleInput{Payments: []services.PaymentInput{{Amount: 3, Method: domain.PayCash}}}, owner)
			mu.Lock()
			defer mu.Unlock()
			var field *services.FieldError
			switch {
			case err == nil:
				won++
			case errors.As(err, &field) && field.Field == "items" && strings.Contains(field.Msg, "Not enough stock"):
				lost++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if won != 1 || lost != 5 {
		t.Fatalf("concurrent last-stock sales: %d won, %d refused; want 1 and 5", won, lost)
	}
	if got := stockOf(t, ctx, products, ws, last.ID); got != 0 {
		t.Fatalf("stock after the last sale = %d", got)
	}
}

func stockOf(t *testing.T, ctx context.Context, products *services.ProductService, ws, id int) int {
	t.Helper()
	p, err := products.GetProduct(ctx, ws, id)
	if err != nil {
		t.Fatal(err)
	}
	return p.StockQuantity
}
