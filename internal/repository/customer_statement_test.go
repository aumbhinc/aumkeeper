package repository

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A statement must reconcile with the customer's own records: opening +
// invoiced + refunded - payments - credits = closing, date boundaries are
// inclusive, and nothing from another customer, a void invoice or another
// workspace appears.
func TestCustomerStatementReconciles(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "stmt-a@example.test")
	other := newWorkspace(t, ctx, pool, "stmt-b@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	customers := NewCustomerRepository(repos)
	ann, err := customers.Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Ann", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	bo, err := customers.Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Bo", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "S", Name: "Thing", Unit: "each", Price: 13, Cost: 5, StockQuantity: 50, Status: "active"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	orders, invoices := NewOrderRepository(repos), NewInvoiceRepository(repos)
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }

	paidSale := func(c domain.Customer, day, qty int, cents int) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: c.ID, OrderDate: d(day), CreatedBy: actor, Status: domain.OrderStatusOpen,
			Items: []domain.OrderItem{{ProductID: product.ID, Quantity: qty}}},
			[]domain.InvoicePayment{{Amount: float64(cents) / 100, Method: domain.PayCash}}, actor.ID, d(day))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	openInvoice := func(c domain.Customer, day, qty int) domain.Invoice {
		t.Helper()
		o, err := orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: c.ID, OrderDate: d(day), Status: "open",
			Items: []domain.OrderItem{{ProductID: product.ID, Quantity: qty}}})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := invoices.Create(ctx, ws.ID, o.ID, d(day), d(day).AddDate(0, 0, 30))
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}

	paidSale(ann, 1, 1, 1300)        // before the range: invoiced and paid, balance 0
	partly := openInvoice(ann, 3, 2) // $26
	if _, err := invoices.AddPayment(ctx, ws.ID, partly.ID, domain.InvoicePayment{PaidOn: d(5), Amount: 10, Method: domain.PayCash, RecordedBy: "x"}, 0); err != nil {
		t.Fatal(err)
	}
	voided := openInvoice(ann, 6, 1)
	if err := invoices.SetStatus(ctx, ws.ID, voided.ID, domain.InvoiceStatusVoid, d(6)); err != nil {
		t.Fatal(err)
	}
	returned := paidSale(ann, 8, 1, 1300)
	openInvoice(bo, 4, 1) // another customer's debt must never appear

	sale, err := orders.Get(ctx, ws.ID, returned.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.SaleReversal{Token: "stmt-token", Kind: domain.SaleRefund, Date: d(9), Reason: "Return", Quote: true,
		Items: map[int]domain.ReturnItem{sale.Items[0].ID: {Quantity: 1, Restock: true}}}
	quote, err := orders.ReverseSale(ctx, ws.ID, returned.ID, actor, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Quote, request.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, returned.ID, actor, request); err != nil {
		t.Fatal(err)
	}

	st, err := CustomerStatement(ctx, pool, ws.ID, ann.ID, d(2), d(9))
	if err != nil {
		t.Fatal(err)
	}
	if st.Opening != 0 || st.Closing != 1600 || st.Invoiced != 3900 || st.Paid != 2300 || st.Credited != 1300 || st.Refunded != 1300 {
		t.Fatalf("statement %+v", st)
	}
	if st.Opening+st.Invoiced+st.Refunded-st.Paid-st.Credited != st.Closing {
		t.Errorf("does not add up: %+v", st)
	}
	kinds := []string{}
	for _, l := range st.Lines {
		kinds = append(kinds, l.Kind)
	}
	want := []string{"invoice", "payment", "invoice", "payment", "credit", "refund"}
	if len(kinds) != len(want) {
		t.Fatalf("lines = %v", kinds)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("lines = %v, want %v", kinds, want)
		}
	}

	// Agrees with the customer's own unpaid total.
	acts, err := customers.Activity(ctx, ws.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got := int64(acts[ann.ID].Unpaid*100 + 0.5); got != st.Closing {
		t.Errorf("closing %d disagrees with customer unpaid %d", st.Closing, got)
	}

	// The customer card's latest payments, returns and refunds come from
	// the same entries, newest first, and never from another customer or
	// the void invoice.
	var money []string
	for _, l := range acts[ann.ID].RecentMoney {
		money = append(money, fmt.Sprintf("%s %d %d", l.Kind, l.Date.Day(), l.Cents))
	}
	wantMoney := []string{"refund 9 1300", "credit 9 -1300", "payment 8 -1300", "payment 5 -1000", "payment 1 -1300"}
	if fmt.Sprint(money) != fmt.Sprint(wantMoney) {
		t.Errorf("recent money = %v, want %v", money, wantMoney)
	}
	if len(acts[bo.ID].RecentMoney) != 0 {
		t.Errorf("Bo paid nothing: %+v", acts[bo.ID].RecentMoney)
	}

	// Date boundaries are inclusive and the opening carries earlier activity.
	one, err := CustomerStatement(ctx, pool, ws.ID, ann.ID, d(5), d(5))
	if err != nil {
		t.Fatal(err)
	}
	if one.Opening != 2600 || len(one.Lines) != 1 || one.Closing != 1600 {
		t.Errorf("single day: %+v", one)
	}
	empty, err := CustomerStatement(ctx, pool, ws.ID, ann.ID, d(20), d(25))
	if err != nil || empty.Opening != 1600 || empty.Closing != 1600 || len(empty.Lines) != 0 {
		t.Errorf("after all activity: %+v %v", empty, err)
	}

	// Another workspace asking for this customer sees nothing.
	foreign, err := CustomerStatement(ctx, pool, other.ID, ann.ID, d(1), d(30))
	if err != nil || len(foreign.Lines) != 0 || foreign.Closing != 0 {
		t.Errorf("foreign workspace: %+v %v", foreign, err)
	}
}
