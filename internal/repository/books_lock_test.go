package repository

// #587 against a real database: an action dated in a closed period fails
// with the specific refusal and leaves no partial rows, and the same
// actions work in an open period or another business.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

func TestClosedPeriodLeavesNoPartialRows(t *testing.T) {
	f := newPOSFixture(t, "period-lock")
	ctx := context.Background()
	drawers := NewCashDrawerStore(f.repos)
	locks := NewBooksLock(f.repos)
	tea := f.product(t, f.ws, "TEA", 80, 10)
	teaOther := f.product(t, f.other, "TEA", 80, 10)
	sell := func(ws domain.Workspace, token string, day time.Time) error {
		item := tea.ID
		if ws.ID == f.other.ID {
			item = teaOther.ID
		}
		_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, OrderDate: day, CreatedBy: domain.User{ID: ws.CreatedBy}, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: token, Items: []domain.OrderItem{{ProductID: item, Quantity: 1}}},
			[]domain.InvoicePayment{{Amount: 80, Method: domain.PayCash}}, ws.CreatedBy, day)
		return err
	}

	// The shop closes its books through today.
	if err := locks.Close(ctx, f.ws.ID, f.ws.CreatedBy, f.day); err != nil {
		t.Fatal(err)
	}
	tables := []string{"orders", "invoices", "invoice_payments", "accounting_journals", "accounting_lines", "cash_drawer_days", "cash_drawer_movements"}
	snapshot := func() map[string]int {
		m := map[string]int{}
		for _, tb := range tables {
			m[tb] = f.count(t, `SELECT COUNT(*) FROM `+tb+` WHERE workspace_id = $1`, f.ws.ID)
		}
		return m
	}
	before := snapshot()
	stock := f.count(t, `SELECT COALESCE(SUM(stock_quantity), 0) FROM products WHERE workspace_id = $1`, f.ws.ID)

	refused := func(what string, err error) {
		t.Helper()
		var pc *accounting.PeriodClosedError
		if !errors.Is(err, accounting.ErrPeriodClosed) || !errors.As(err, &pc) || !strings.Contains(err.Error(), "Books are closed through") {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused("counter sale", sell(f.ws, "closed-sale", f.day))
	refused("drawer open", drawers.Record(ctx, f.ws.ID, f.ws.CreatedBy, f.day, domain.DrawerAction{Kind: "open", Token: "o", Cents: 10_000}))

	after := snapshot()
	for _, tb := range tables {
		if after[tb] != before[tb] {
			t.Errorf("%s: %d rows before, %d after a refused action", tb, before[tb], after[tb])
		}
	}
	if got := f.count(t, `SELECT COALESCE(SUM(stock_quantity), 0) FROM products WHERE workspace_id = $1`, f.ws.ID); got != stock {
		t.Errorf("stock moved from %d to %d by a refused sale", stock, got)
	}

	// The other business, with no lock, sells and opens its drawer on the same day.
	if err := sell(f.other, "other-sale", f.day); err != nil {
		t.Fatalf("other business sale: %v", err)
	}
	if err := drawers.Record(ctx, f.other.ID, f.other.CreatedBy, f.day, domain.DrawerAction{Kind: "open", Token: "o", Cents: 10_000}); err != nil {
		t.Fatalf("other business drawer: %v", err)
	}

	// Reopened, the same actions go through.
	if err := locks.Reopen(ctx, f.ws.ID, f.ws.CreatedBy, time.Time{}, "Owner reopened to finish the day"); err != nil {
		t.Fatal(err)
	}
	if err := sell(f.ws, "open-sale", f.day); err != nil {
		t.Fatalf("sale after reopening: %v", err)
	}
	if err := drawers.Record(ctx, f.ws.ID, f.ws.CreatedBy, f.day, domain.DrawerAction{Kind: "open", Token: "o", Cents: 10_000}); err != nil {
		t.Fatalf("drawer after reopening: %v", err)
	}
}
