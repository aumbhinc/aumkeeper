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

func TestSaleReversalReconcilesFullRefund(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "refund-owner@example.test")
	neighbor := newWorkspace(t, ctx, pool, "refund-neighbor@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws.ID, SKU: "REFUND", Name: "Test product", Unit: "each", Price: 10,
		Cost: 6, StockQuantity: 5, Status: domain.ProductStatusActive,
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	orders := NewOrderRepository(repos)
	if err := setTestRate(ctx, orders, ws.ID, 7); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	o, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}},
	}, []domain.InvoicePayment{{Amount: 4.70, Method: domain.PayCash}, {Amount: 6, Method: domain.PayCard}}, actor.ID, day)
	if err != nil {
		t.Fatal(err)
	}
	dashboard := &dashboardRepository{repos: repos}
	checkDashboard := func(wantSales, wantCollected float64, wantCOGS, wantProfit int64) {
		t.Helper()
		business, err := dashboard.Business(ctx, ws.ID, day, day, day.AddDate(0, -1, 0), day.AddDate(0, 0, -1))
		if err != nil {
			t.Fatal(err)
		}
		profit, err := dashboard.Profit(ctx, ws.ID, day, day)
		if err != nil {
			t.Fatal(err)
		}
		grossProfit, ok := profit.GrossProfit()
		if !ok || grossProfit != wantProfit || profit.KnownCostCents != wantCOGS ||
			business.SalesToday != wantSales || business.Last7[6].Amount != wantSales || business.CollectedToday != wantCollected {
			t.Fatalf("dashboard %+v, profit %+v, gross profit %d known %v", business, profit, grossProfit, ok)
		}
	}
	checkDashboard(10, 10.70, 600, 400)
	sale, err := orders.Get(ctx, ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	itemID := sale.Items[0].ID
	request := domain.SaleReversal{
		Token: "test-idempotency-token", Kind: domain.SaleRefund, Date: day, Reason: "Customer return", Quote: true,
		Items: map[int]domain.ReturnItem{itemID: {Quantity: 1, Restock: true}},
	}
	if _, err := orders.ReverseSale(ctx, neighbor.ID, o.ID, domain.User{ID: neighbor.CreatedBy}, request); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace reversal: %v", err)
	}
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, domain.User{ID: neighbor.CreatedBy}, request); !errors.Is(err, ErrReversalRole) {
		t.Fatalf("unauthorized reversal: %v", err)
	}
	quote, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if quote.NetCents != 1000 || quote.TaxCents != 70 || len(quote.Tenders) != 2 ||
		quote.Tenders[0].Cents != 470 || quote.Tenders[1].Cents != 600 {
		t.Fatalf("quote = %+v", quote)
	}
	checkDashboard(10, 10.70, 600, 400)
	request.Quote, request.Confirmation = false, quote.Confirmation
	type attempt struct {
		reversal domain.SaleReversal
		err      error
	}
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			reversal, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, request)
			attempts <- attempt{reversal, err}
		}()
	}
	first, replay := <-attempts, <-attempts
	if first.err != nil || replay.err != nil || first.reversal.ID == 0 || replay.reversal.ID != first.reversal.ID {
		t.Fatalf("concurrent replay: %+v, %+v", first, replay)
	}
	request.Token = "another-token"
	request.Quote = true
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, request); !errors.Is(err, ErrInvalidReversal) {
		t.Fatalf("second refund error = %v", err)
	}
	checkDashboard(0, 0, 0, 0)

	var stock, imbalanced, journals int
	if err := pool.QueryRow(ctx, "SELECT stock_quantity FROM products WHERE id=$1", product.ID).Scan(&stock); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM (
		SELECT account_id FROM accounting_lines WHERE workspace_id = $1
		GROUP BY account_id HAVING SUM(debit_cents) <> SUM(credit_cents)
	) residual`, ws.ID).Scan(&imbalanced); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM accounting_journals WHERE workspace_id=$1 AND posted", ws.ID).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if stock != 5 || imbalanced != 0 || journals != 2 {
		t.Fatalf("stock=%d, unsettled accounts=%d, journals=%d", stock, imbalanced, journals)
	}
	if err := NewInvoiceRepository(repos).DeletePayment(ctx, ws.ID, o.InvoiceID, sale.Payments[0].ID); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("delete reversed payment: %v", err)
	}

	// A void must cover the full sale before the next business date.
	voidOrder, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 2}},
	}, []domain.InvoicePayment{{Amount: 21.40, Method: domain.PayCash}}, actor.ID, day)
	if err != nil {
		t.Fatal(err)
	}
	voidRequest := domain.SaleReversal{
		Token: "test-void-token", Kind: domain.SaleVoid, Date: day.AddDate(0, 0, 1), Reason: "Cashier error", Quote: true,
	}
	if _, err := orders.ReverseSale(ctx, ws.ID, voidOrder.ID, actor, voidRequest); !errors.Is(err, ErrInvalidReversal) {
		t.Fatalf("late void error = %v", err)
	}
	voidRequest.Date = day
	voidQuote, err := orders.ReverseSale(ctx, ws.ID, voidOrder.ID, actor, voidRequest)
	if err != nil || voidQuote.NetCents != 2000 || voidQuote.TaxCents != 140 {
		t.Fatalf("void quote %+v: %v", voidQuote, err)
	}
	voidRequest.Quote, voidRequest.Confirmation = false, voidQuote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, voidOrder.ID, actor, voidRequest); err != nil {
		t.Fatal(err)
	}
	checkDashboard(0, 0, 0, 0)

}
