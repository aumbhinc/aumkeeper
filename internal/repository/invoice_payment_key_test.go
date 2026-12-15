package repository

// #583: recording an invoice part payment is idempotent per form key.
// Needs TEST_DATABASE_URL; skipped without it.

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

type payKeyFixture struct {
	pool      *pgxpool.Pool
	repo      InvoiceRepository
	ws, other domain.Workspace
	inv       domain.Invoice
	day       time.Time
}

func newPayKeyFixture(t *testing.T) *payKeyFixture { return newPayKeyFixtureAs(t, false) }

// newPayKeyFixtureAs builds the fixture; historical stores the invoice
// with no issue journal, as one issued before issue journals existed.
func newPayKeyFixtureAs(t *testing.T, historical bool) *payKeyFixture {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "TRUNCATE invoices, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	f := &payKeyFixture{pool: pool, day: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)}
	f.ws = newWorkspace(t, ctx, pool, "a@example.com")
	f.other = newWorkspace(t, ctx, pool, "b@example.com")
	cust, err := NewCustomerRepository(New(pool)).Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, Company: "Acme", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	item, err := NewProductRepository(New(pool)).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "BIG", Name: "Big", Unit: "each", Price: 142, StockQuantity: 10, Status: "active"}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := NewOrderRepository(New(pool)).Create(ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: f.day, Status: "open",
		Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 2}}}) // $284.00
	if err != nil {
		t.Fatal(err)
	}
	f.repo = NewInvoiceRepository(New(pool))
	if historical {
		f.inv = domain.Invoice{WorkspaceID: f.ws.ID, OrderID: o.ID}
		if err := pool.QueryRow(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
			VALUES ($1, 1, $2, $3, $3, 284, 'unpaid') RETURNING id`, f.ws.ID, o.ID, f.day).Scan(&f.inv.ID); err != nil {
			t.Fatal(err)
		}
		return f
	}
	f.inv, err = f.repo.Create(ctx, f.ws.ID, o.ID, f.day, f.day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *payKeyFixture) pay(amount float64, key string) (domain.Invoice, error) {
	return f.repo.AddPayment(context.Background(), f.ws.ID, f.inv.ID,
		domain.InvoicePayment{PaidOn: f.day, Amount: amount, Method: domain.PayCash, RequestKey: key}, 0)
}

// state returns the payment rows and the books' journals for the workspace,
// and what the invoice shows as paid.
func (f *payKeyFixture) state(t *testing.T) (rows, journals int, paid float64) {
	t.Helper()
	ctx := context.Background()
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM invoice_payments WHERE workspace_id = $1`, f.ws.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT amount_paid::float8 FROM invoices WHERE id = $1 AND workspace_id = $2`, f.inv.ID, f.ws.ID).Scan(&paid); err != nil {
		t.Fatal(err)
	}
	return
}

func TestRecordPaymentDoubleSubmit(t *testing.T) {
	f := newPayKeyFixture(t)
	key := "form-key-0000001a"
	first, err := f.pay(100, key)
	if err != nil || first.AmountPaid != 100 || first.Status != domain.InvoiceStatusUnpaid {
		t.Fatalf("first submit: %+v %v", first, err)
	}
	_, journals0, _ := f.state(t) // the first payment's own journal (#583)
	again, err := f.pay(100, key)
	if err != nil {
		t.Fatalf("second submit must not be an error: %v", err)
	}
	if again.AmountPaid != 100 || again.Status != first.Status || again.ID != first.ID {
		t.Errorf("second submit returned %+v, want the first result %+v", again, first)
	}
	rows, journals, paid := f.state(t)
	if rows != 1 || paid != 100 {
		t.Errorf("rows = %d, paid = %.2f, want 1 and 100.00", rows, paid)
	}
	if journals != journals0 {
		t.Errorf("journals %d -> %d: a repeat must add no journal effect", journals0, journals)
	}
	// Another workspace cannot replay the key against this invoice.
	if _, err := f.repo.AddPayment(context.Background(), f.other.ID, f.inv.ID,
		domain.InvoicePayment{PaidOn: f.day, Amount: 100, Method: domain.PayCash, RequestKey: key}, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace: %v", err)
	}
	if rows, _, paid := f.state(t); rows != 1 || paid != 100 {
		t.Errorf("after other-workspace attempt: rows = %d, paid = %.2f", rows, paid)
	}
}

func TestRecordPaymentDoubleSubmitOfFullBalance(t *testing.T) {
	f := newPayKeyFixture(t)
	key := "form-key-0000002b"
	if _, err := f.pay(284, key); err != nil {
		t.Fatal(err)
	}
	again, err := f.pay(284, key)
	if err != nil || again.Status != domain.InvoiceStatusPaid || again.AmountPaid != 284 {
		t.Fatalf("repeat after paying in full: %+v %v", again, err)
	}
	if rows, _, _ := f.state(t); rows != 1 {
		t.Errorf("rows = %d, want 1", rows)
	}
}

func TestRecordPaymentSameAmountDifferentKeys(t *testing.T) {
	f := newPayKeyFixture(t)
	for _, key := range []string{"form-key-0000003c", "form-key-0000004d"} {
		if _, err := f.pay(100, key); err != nil {
			t.Fatalf("payment %s: %v", key, err)
		}
	}
	if rows, _, paid := f.state(t); rows != 2 || paid != 200 {
		t.Errorf("rows = %d, paid = %.2f, want 2 and 200.00", rows, paid)
	}
	// Without a key there is no repeat check, as before.
	if _, err := f.pay(10, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pay(10, ""); err != nil {
		t.Fatal(err)
	}
	if rows, _, _ := f.state(t); rows != 4 {
		t.Errorf("rows = %d, want 4", rows)
	}
}

func TestRecordPaymentConcurrentDoubleSubmit(t *testing.T) {
	f := newPayKeyFixture(t)
	key := "form-key-0000005e"
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	got := make([]domain.Invoice, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], errs[i] = f.pay(100, key)
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Errorf("submit %d: %v", i, errs[i])
		} else if got[i].AmountPaid != 100 {
			t.Errorf("submit %d returned paid %.2f, want 100.00", i, got[i].AmountPaid)
		}
	}
	if rows, _, paid := f.state(t); rows != 1 || paid != 100 {
		t.Errorf("rows = %d, paid = %.2f, want 1 and 100.00", rows, paid)
	}
}

func TestRecordPaymentKeyOnAnotherInvoiceRefused(t *testing.T) {
	f := newPayKeyFixture(t)
	key := "form-key-0000006f"
	if _, err := f.pay(100, key); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cust, err := NewCustomerRepository(New(f.pool)).Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, Company: "Beta", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	item, err := NewProductRepository(New(f.pool)).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "SM", Name: "Small", Unit: "each", Price: 50, StockQuantity: 10, Status: "active"}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := NewOrderRepository(New(f.pool)).Create(ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: f.day, Status: "open",
		Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	inv2, err := f.repo.Create(ctx, f.ws.ID, o.ID, f.day, f.day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.AddPayment(ctx, f.ws.ID, inv2.ID, domain.InvoicePayment{PaidOn: f.day, Amount: 10, Method: domain.PayCash, RequestKey: key}, 0); !errors.Is(err, ErrPaymentKey) {
		t.Errorf("key reused on another invoice: %v", err)
	}
	if rows, _, _ := f.state(t); rows != 1 {
		t.Errorf("rows = %d, want 1", rows)
	}
}

// Back brings the form back with its old key. A different payment under it
// must be refused, not reported as saved (#583).
func TestRecordPaymentKeyReusedWithDifferentPayment(t *testing.T) {
	f := newPayKeyFixture(t)
	key := "form-key-0000002b"
	if _, err := f.pay(100, key); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, p := range map[string]domain.InvoicePayment{
		"amount": {PaidOn: f.day, Amount: 50, Method: domain.PayCash},
		"method": {PaidOn: f.day, Amount: 100, Method: domain.PayCheck},
		"date":   {PaidOn: f.day.AddDate(0, 0, 1), Amount: 100, Method: domain.PayCash},
		"note":   {PaidOn: f.day, Amount: 100, Method: domain.PayCash, Note: "other"},
	} {
		p.RequestKey = key
		if _, err := f.repo.AddPayment(ctx, f.ws.ID, f.inv.ID, p, 0); !errors.Is(err, ErrPaymentKeyChanged) || !errors.Is(err, ErrPaymentKey) {
			t.Errorf("%s changed: err = %v, want ErrPaymentKeyChanged", name, err)
		}
	}
	if rows, _, paid := f.state(t); rows != 1 || paid != 100 {
		t.Errorf("rows = %d, paid = %.2f, want 1 and 100.00", rows, paid)
	}
	// The exact repeat still succeeds, once.
	if _, err := f.pay(100, key); err != nil {
		t.Errorf("exact repeat: %v", err)
	}
	if rows, _, _ := f.state(t); rows != 1 {
		t.Errorf("rows = %d after the exact repeat", rows)
	}
}
