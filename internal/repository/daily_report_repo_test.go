package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// #1100 against a real database: the daily report reads today's counter
// sale, its profit, a manual expense, stock at cost and a product that sold
// out, and leaves another business's records out.
func TestDailyReportReadsOneBusinessDay(t *testing.T) {
	f := newPOSFixture(t, "daily-report")
	ctx := context.Background()
	item := f.product(t, f.ws, "DAILY", 10, 4)
	empty := f.product(t, f.ws, "EMPTY", 5, 2)
	f.product(t, f.other, "OTHER", 99, 1)

	if _, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
		WalkIn: true, ClientToken: "daily-1", Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 2}, {ProductID: empty.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 25, Method: domain.PayCash}}, f.actor.ID, f.day); err != nil {
		t.Fatalf("counter sale: %v", err)
	}
	// The last of EMPTY is gone after the sale.
	if _, err := f.pool.Exec(ctx, `UPDATE products SET stock_quantity = 0, reorder_level = 3 WHERE id = $1`, empty.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLedgerRepository(f.repos).Create(ctx, domain.LedgerEntry{WorkspaceID: f.ws.ID, Date: f.day,
		Kind: "expense", Category: "Supplies", Description: "Bags", Amount: 7.5}, f.ws.CreatedBy); err != nil {
		t.Fatalf("expense: %v", err)
	}

	now := f.day.Add(15 * time.Hour)
	rep, err := NewDailyReportRepository(f.repos).Read(ctx, f.ws.ID, DailyReportScope{
		Today: f.day, Yesterday: f.day.AddDate(0, 0, -1),
		Start: f.day, End: f.day.AddDate(0, 0, 1), Now: now,
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if rep.SalesToday != 25 || rep.OrdersToday != 1 || rep.CounterSales != 25 || rep.OnlineSales != 0 || rep.CollectedToday != 25 {
		t.Errorf("sales %v orders %d counter %v online %v collected %v", rep.SalesToday, rep.OrdersToday, rep.CounterSales, rep.OnlineSales, rep.CollectedToday)
	}
	if !rep.GrossProfitKnown || rep.GrossProfit != 15 {
		t.Errorf("gross profit %v known %v, want 15", rep.GrossProfit, rep.GrossProfitKnown)
	}
	if rep.ExpensesToday != 7.5 {
		t.Errorf("expenses %v, want 7.50", rep.ExpensesToday)
	}
	if net, ok := rep.EstimatedNet(); !ok || net != 7.5 {
		t.Errorf("estimated net %v %v, want 7.50", net, ok)
	}
	if rep.InventoryCost != 98*4 || rep.StockedProducts != 1 || rep.OutOfStock != 1 {
		t.Errorf("inventory %v stocked %d out %d", rep.InventoryCost, rep.StockedProducts, rep.OutOfStock)
	}
	var stockout bool
	for _, e := range rep.Exceptions {
		if e.Kind == domain.ExceptionStockout && e.Link == "/purchasing" {
			stockout = true
		}
		if e.Title != "" && (strings.Contains(e.Title, "OTHER") || strings.Contains(e.Detail, "OTHER")) {
			t.Errorf("another business's product in the report: %+v", e)
		}
	}
	if !stockout {
		t.Errorf("no stockout exception for the empty product: %+v", rep.Exceptions)
	}

	// Another business sees none of it.
	other, err := NewDailyReportRepository(f.repos).Read(ctx, f.other.ID, DailyReportScope{
		Today: f.day, Yesterday: f.day.AddDate(0, 0, -1), Start: f.day, End: f.day.AddDate(0, 0, 1), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if other.SalesToday != 0 || other.ExpensesToday != 0 || other.OrdersToday != 0 {
		t.Errorf("other business report shows A's records: %+v", other)
	}
}
