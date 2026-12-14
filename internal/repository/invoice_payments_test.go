package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Partial payments: any number of payments by any method until the
// invoice is paid; removing one reopens it; voiding needs no payments.
func TestInvoicePartialPayments(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE invoices, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	cust, err := NewCustomerRepository(New(pool)).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Acme", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := NewProductRepository(New(pool)).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "RICE", Name: "Rice", Unit: "bag", Price: 12.99, StockQuantity: 10, Status: "active"}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	o, err := NewOrderRepository(New(pool)).Create(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: cust.ID, OrderDate: day, Status: "open",
		Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}}) // $25.98
	if err != nil {
		t.Fatal(err)
	}
	repo := NewInvoiceRepository(New(pool))
	inv, err := repo.Create(ctx, ws.ID, o.ID, day, day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	pay := func(amount float64, method string, on time.Time) (domain.Invoice, error) {
		return repo.AddPayment(ctx, ws.ID, inv.ID, domain.InvoicePayment{PaidOn: on, Amount: amount, Method: method, Reference: "r", RecordedBy: "a@example.com"}, 0)
	}

	got, err := pay(10, domain.PayCash, day)
	if err != nil || got.Status != domain.InvoiceStatusUnpaid || got.AmountPaid != 10 {
		t.Fatalf("first part: %+v %v", got, err)
	}
	if _, err := pay(20, domain.PayCard, day); !errors.Is(err, ErrOverpayment) {
		t.Errorf("more than the balance: %v", err)
	}
	if _, err := repo.AddPayment(ctx, other.ID, inv.ID, domain.InvoicePayment{PaidOn: day, Amount: 1, Method: domain.PayCash}, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace: %v", err)
	}
	if err := repo.SetStatus(ctx, ws.ID, inv.ID, domain.InvoiceStatusVoid, day); !errors.Is(err, ErrHasPayments) {
		t.Errorf("void with a payment: %v", err)
	}
	got, err = pay(15.98, domain.PayCheck, day.AddDate(0, 0, 2))
	if err != nil || got.Status != domain.InvoiceStatusPaid || !got.PaidOn.Equal(day.AddDate(0, 0, 2)) {
		t.Fatalf("final part: %+v %v", got, err)
	}
	if _, err := pay(1, domain.PayCash, day); !errors.Is(err, ErrStatusChange) {
		t.Errorf("paying a paid invoice: %v", err)
	}

	list, err := repo.List(ctx, ws.ID, 10)
	if err != nil || len(list) != 1 || len(list[0].Payments) != 2 || list[0].AmountPaid != 25.98 || list[0].Balance() != 0 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if p := list[0].Payments; p[0].Method != domain.PayCash || p[1].Method != domain.PayCheck || p[0].RecordedBy != "a@example.com" {
		t.Errorf("payments: %+v", p)
	}

	// Foreign payment deletion must not reopen the owner's paid invoice.
	if err := repo.DeletePayment(ctx, other.ID, inv.ID, list[0].Payments[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign payment deletion: %v", err)
	}
	ownerInvoices, err := repo.List(ctx, ws.ID, 10)
	if err != nil || len(ownerInvoices) != 1 || len(ownerInvoices[0].Payments) != 2 || ownerInvoices[0].Balance() != 0 || ownerInvoices[0].Status != domain.InvoiceStatusPaid {
		t.Fatalf("owner invoice changed: %+v %v", ownerInvoices, err)
	}
	if foreign, err := repo.List(ctx, other.ID, 10); err != nil || len(foreign) != 0 {
		t.Fatalf("foreign invoice/payment list: %+v %v", foreign, err)
	}

	// Each payment is income on its own day in the ledger.
	entries, err := NewLedgerRepository(New(pool)).List(ctx, ws.ID, day, day.AddDate(0, 0, 5))
	if err != nil {
		t.Fatal(err)
	}
	var cash, check bool
	for _, e := range entries {
		cash = cash || (e.Amount == 10 && e.Date.Equal(day) && strings.HasSuffix(e.Description, "(cash)"))
		check = check || (e.Amount == 15.98 && strings.HasSuffix(e.Description, "(check)"))
	}
	if !cash || !check {
		t.Errorf("ledger: %+v", entries)
	}

	// Removing a payment reopens the invoice; "mark paid" records the rest.
	if err := repo.DeletePayment(ctx, ws.ID, inv.ID, list[0].Payments[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeletePayment(ctx, ws.ID, inv.ID, list[0].Payments[1].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
	list, _ = repo.List(ctx, ws.ID, 10)
	if list[0].Status != domain.InvoiceStatusUnpaid || list[0].Balance() != 15.98 || !list[0].PartlyPaid() || !list[0].PaidOn.IsZero() {
		t.Errorf("after removing: %+v", list[0])
	}
	if err := repo.SetStatus(ctx, ws.ID, inv.ID, domain.InvoiceStatusPaid, day.AddDate(0, 0, 4)); err != nil {
		t.Fatal(err)
	}
	list, _ = repo.List(ctx, ws.ID, 10)
	if last := list[0].Payments[len(list[0].Payments)-1]; list[0].Status != domain.InvoiceStatusPaid || last.Amount != 15.98 || last.Method != domain.PayOther {
		t.Errorf("mark paid records the balance: %+v", list[0])
	}

	// Owed amounts use the balance.
	if _, err := pool.Exec(ctx, "UPDATE invoices SET status = 'unpaid', amount_paid = 10, paid_on = NULL WHERE id = $1", inv.ID); err != nil {
		t.Fatal(err)
	}
	acts, err := NewCustomerRepository(New(pool)).Activity(ctx, ws.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if a := acts[cust.ID]; a.Unpaid < 15.97 || a.Unpaid > 15.99 {
		t.Errorf("customer unpaid should be the balance: %v", a.Unpaid)
	}
	// The next step is to collect on the oldest unpaid invoice, for its balance.
	if a := acts[cust.ID]; a.OldestUnpaidID != inv.ID || a.OldestUnpaidNumber != inv.Number || a.OldestUnpaidBalance < 15.97 || a.OldestUnpaidBalance > 15.99 {
		t.Errorf("oldest unpaid invoice: %+v (want invoice %d)", a, inv.ID)
	}
	// The customer sheet shows what was paid and what is still due on each
	// order's invoice, and what was refunded on it (issue 438).
	if a := acts[cust.ID]; len(a.RecentOrders) == 0 {
		t.Fatal("no recent orders for the customer")
	} else if o := a.RecentOrders[0]; o.InvoiceID != inv.ID || o.InvoicePaid != 10 || o.InvoiceDue < 15.97 || o.InvoiceDue > 15.99 || o.Returned != 0 || o.Voided {
		t.Errorf("recent order before any refund: %+v", o)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO sale_reversals (order_id, token, confirmation, kind, reversal_date, reason, actor_email, net_cents, tax_cents)
		SELECT order_id, 'refund-438', repeat('a', 64), 'refund', $2, 'Damaged', 'owner@example.test', 500, 41
		FROM invoices WHERE id = $1`, inv.ID, day); err != nil {
		t.Fatal(err)
	}
	acts, err = NewCustomerRepository(New(pool)).Activity(ctx, ws.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if o := acts[cust.ID].RecentOrders[0]; o.Returned < 5.40 || o.Returned > 5.42 || o.Voided {
		t.Errorf("recent order after a $5.41 refund: %+v", o)
	}
}
