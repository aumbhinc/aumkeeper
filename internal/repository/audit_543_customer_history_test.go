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

// Workflow audit #543 (customer history through support resolution). The
// current build has no support cases, private case notes or contact consent
// (see docs/audits/543-customer-support-trace.md), so these tests cover only
// the parts that exist: customer history, balances, returns and the refund
// guard. All records are synthetic.

func audit543Pool(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Two customers share a name. Purchases, partial payments and a return must
// attach to the right person, and each balance must equal what that person's
// own order history says.
func TestAudit543SameNameCustomersKeepSeparateHistory(t *testing.T) {
	ctx := context.Background()
	pool := audit543Pool(t, ctx)
	ws := newWorkspace(t, ctx, pool, "audit543-a@example.test")
	other := newWorkspace(t, ctx, pool, "audit543-b@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	customers := NewCustomerRepository(repos)
	newSam := func(workspace int, email string) domain.Customer {
		t.Helper()
		c, err := customers.Create(ctx, domain.Customer{WorkspaceID: workspace, FirstName: "Sam", LastName: "Rivera", Email: email, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	sam1, sam2 := newSam(ws.ID, "sam.one@example.test"), newSam(ws.ID, "sam.two@example.test")
	foreign := newSam(other.ID, "sam.three@example.test")

	product, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "A543", Name: "Thing", Unit: "each", Price: 10, Cost: 4, StockQuantity: 50, Status: "active"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	orders, invoices := NewOrderRepository(repos), NewInvoiceRepository(repos)
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }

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
	pay := func(inv domain.Invoice, day int, amount float64) {
		t.Helper()
		if _, err := invoices.AddPayment(ctx, ws.ID, inv.ID, domain.InvoicePayment{PaidOn: d(day), Amount: amount, Method: domain.PayCash, RecordedBy: "audit"}, 0); err != nil {
			t.Fatal(err)
		}
	}

	pay(openInvoice(sam1, 3, 3), 5, 12) // $30 invoiced, $12 paid: owes $18
	pay(openInvoice(sam2, 4, 2), 6, 5)  // $20 invoiced, $5 paid: owes $15
	returned, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: sam1.ID, OrderDate: d(8), CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, actor.ID, d(8))
	if err != nil {
		t.Fatal(err)
	}
	sale, err := orders.Get(ctx, ws.ID, returned.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.SaleReversal{Token: "audit543-return", Kind: domain.SaleRefund, Date: d(9), Reason: "Return", Quote: true,
		Items: map[int]domain.ReturnItem{sale.Items[0].ID: {Quantity: 1, Restock: true}}}
	quote, err := orders.ReverseSale(ctx, ws.ID, returned.ID, actor, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Quote, request.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, returned.ID, actor, request); err != nil {
		t.Fatal(err)
	}

	// Name matching is a suggestion for the owner; it never merges by itself.
	pairs, err := FindDuplicateCustomers(ctx, pool, ws.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	suggested := false
	for _, p := range pairs {
		if (p.A.ID == sam1.ID && p.B.ID == sam2.ID) || (p.A.ID == sam2.ID && p.B.ID == sam1.ID) {
			suggested = true
		}
		if p.A.ID == foreign.ID || p.B.ID == foreign.ID {
			t.Errorf("another workspace's customer appeared in suggestions: %+v", p)
		}
	}
	if !suggested {
		t.Error("same-name customers were not offered as a possible duplicate")
	}
	var still int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM customers WHERE workspace_id = $1`, ws.ID).Scan(&still); err != nil || still != 2 {
		t.Fatalf("customers after duplicate scan: %d, %v", still, err)
	}

	acts, err := customers.Activity(ctx, ws.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	// Order history, computed straight from the tables per customer id.
	history := func(customerID int) (invoiced, paid, owed int64, orderCount int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE(sum(i.amount*100) FILTER (WHERE i.status <> 'void'), 0)::bigint,
			       COALESCE((SELECT sum(p.amount*100) FROM invoice_payments p JOIN invoices pi ON pi.id = p.invoice_id
			                 JOIN orders po ON po.id = pi.order_id WHERE po.customer_id = $2 AND po.workspace_id = $1), 0)::bigint,
			       COALESCE(sum((i.amount - i.amount_paid)*100) FILTER (WHERE i.status = 'unpaid'), 0)::bigint,
			       count(DISTINCT o.id)::int
			FROM orders o LEFT JOIN invoices i ON i.order_id = o.id
			WHERE o.workspace_id = $1 AND o.customer_id = $2`, ws.ID, customerID).Scan(&invoiced, &paid, &owed, &orderCount); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, tc := range []struct {
		name                         string
		c                            domain.Customer
		invoiced, paid, owed, closed int64
		orders                       int
	}{
		{"first Sam (partial payment and a returned sale)", sam1, 4000, 2200, 1800, 1800, 2},
		{"second Sam (partial payment only)", sam2, 2000, 500, 1500, 1500, 1},
	} {
		invoiced, paid, owed, n := history(tc.c.ID)
		if invoiced != tc.invoiced || paid != tc.paid || owed != tc.owed || n != tc.orders {
			t.Errorf("%s: history invoiced %d paid %d owed %d orders %d", tc.name, invoiced, paid, owed, n)
		}
		st, err := CustomerStatement(ctx, pool, ws.ID, tc.c.ID, d(1), d(30))
		if err != nil {
			t.Fatal(err)
		}
		if st.Closing != tc.closed || st.Opening+st.Invoiced+st.Refunded-st.Paid-st.Credited != st.Closing {
			t.Errorf("%s: statement %+v, want closing %d", tc.name, st, tc.closed)
		}
		if st.Closing != owed {
			t.Errorf("%s: statement closing %d disagrees with order history %d", tc.name, st.Closing, owed)
		}
		if got := int64(acts[tc.c.ID].Unpaid*100 + 0.5); got != owed || acts[tc.c.ID].Orders != tc.orders {
			t.Errorf("%s: customer card unpaid %d orders %d, want %d and %d", tc.name, got, acts[tc.c.ID].Orders, owed, tc.orders)
		}
	}
	// Only the first Sam has a return; nothing leaks to the namesake.
	st2, _ := CustomerStatement(ctx, pool, ws.ID, sam2.ID, d(1), d(30))
	if st2.Refunded != 0 || st2.Credited != 0 {
		t.Errorf("second Sam shows a return: %+v", st2)
	}
	// A second store sees none of this, and its own Sam has no history.
	if st, err := CustomerStatement(ctx, pool, other.ID, sam1.ID, d(1), d(30)); err != nil || len(st.Lines) != 0 || st.Closing != 0 {
		t.Errorf("second store read the first store's statement: %+v, %v", st, err)
	}
	if acts, err := customers.Activity(ctx, other.ID, 5); err != nil || len(acts) != 0 {
		t.Errorf("second store activity: %+v, %v", acts, err)
	}
}

// Closing a support task, or any other non-financial step, cannot refund a
// sale: a refund needs an owner or admin, a quote and its confirmation.
func TestAudit543RefundNeedsAuthorityAndConfirmation(t *testing.T) {
	ctx := context.Background()
	pool := audit543Pool(t, ctx)
	ws := newWorkspace(t, ctx, pool, "audit543-refund@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	customer, err := NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws.ID, FirstName: "Sam", LastName: "Rivera", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "R543", Name: "Thing", Unit: "each", Price: 10, Cost: 4, StockQuantity: 20, Status: "active"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	orders := NewOrderRepository(repos)
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	o, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: customer.ID, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, actor.ID, day)
	if err != nil {
		t.Fatal(err)
	}
	sale, err := orders.Get(ctx, ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	reversals := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM sale_reversals WHERE order_id = $1`, o.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A support case does not exist yet, so the closest analog is an
	// ordinary task titled like a resolution. Finishing it moves no money.
	tasks := NewTaskRepository(repos)
	task, err := tasks.Create(ctx, domain.Task{WorkspaceID: ws.ID, Title: "Resolve dispute for Sam", Priority: "medium", Status: domain.TaskTodo, CreatedBy: actor.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := tasks.SetStatus(ctx, ws.ID, task.ID, domain.TaskDone, day); err != nil {
		t.Fatal(err)
	}
	if reversals() != 0 {
		t.Fatal("finishing a task created a sale reversal")
	}

	request := domain.SaleReversal{Token: "audit543-refund", Kind: domain.SaleRefund, Date: day, Reason: "Disputed purchase", Quote: true,
		Items: map[int]domain.ReturnItem{sale.Items[0].ID: {Quantity: 1, Restock: true}}}

	// A restricted staff role (workspace member) cannot even get a quote.
	accounts := NewAccountRepository(repos)
	member, err := accounts.UpsertUser(ctx, "audit543-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, domain.User{ID: member.ID}, request); !errors.Is(err, ErrReversalRole) {
		t.Fatalf("member quote: %v, want ErrReversalRole", err)
	}
	confirmed := request
	confirmed.Quote = false
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, domain.User{ID: member.ID}, confirmed); !errors.Is(err, ErrReversalRole) {
		t.Fatalf("member refund: %v, want ErrReversalRole", err)
	}

	// The owner still needs the quote's confirmation: none, or a made-up
	// one, is refused and nothing is written.
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, confirmed); !errors.Is(err, ErrInvalidReversal) {
		t.Fatalf("refund without confirmation: %v", err)
	}
	confirmed.Confirmation = "not-a-real-confirmation"
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, confirmed); !errors.Is(err, ErrInvalidReversal) {
		t.Fatalf("refund with forged confirmation: %v", err)
	}
	if reversals() != 0 {
		t.Fatal("a refused refund left a reversal behind")
	}
	var paid float64
	if err := pool.QueryRow(ctx, `SELECT amount_paid::float8 FROM invoices WHERE order_id = $1`, o.ID).Scan(&paid); err != nil || paid != 10 {
		t.Fatalf("invoice paid after refused refunds: %v, %v", paid, err)
	}

	// With authority and the real confirmation, exactly one reversal exists.
	quote, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if reversals() != 0 {
		t.Fatal("asking for a quote wrote a reversal")
	}
	request.Quote, request.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, request); err != nil {
		t.Fatal(err)
	}
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, request); err != nil {
		t.Fatalf("repeat of the same request: %v", err)
	}
	if reversals() != 1 {
		t.Fatalf("reversals = %d, want 1 after a repeated request", reversals())
	}
}
