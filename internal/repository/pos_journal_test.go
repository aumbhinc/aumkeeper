package repository

// Books 05 (#577) against a real database: every counter sale posts its
// journal in the sale's own transaction. Uses unique emails on the shared
// test database; skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

type posFixture struct {
	pool   *pgxpool.Pool
	repos  *Repositories
	orders OrderRepository
	ws     domain.Workspace
	other  domain.Workspace
	actor  domain.User
	day    time.Time
}

func newPOSFixture(t *testing.T, tag string) posFixture {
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
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	stamp := fmt.Sprintf("%s-%d", tag, time.Now().UnixNano())
	ws := newWorkspace(t, ctx, pool, "pos-"+stamp+"@example.test")
	other := newWorkspace(t, ctx, pool, "pos-other-"+stamp+"@example.test")
	repos := New(pool)
	return posFixture{pool: pool, repos: repos, orders: NewOrderRepository(repos), ws: ws, other: other,
		actor: domain.User{ID: ws.CreatedBy}, day: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}
}

func (f posFixture) product(t *testing.T, ws domain.Workspace, sku string, price, cost float64) domain.Product {
	t.Helper()
	p, err := NewProductRepository(f.repos).Create(context.Background(), domain.Product{
		WorkspaceID: ws.ID, SKU: sku, Name: "Item " + sku, Unit: "each", Price: price, Cost: cost,
		StockQuantity: 100, Status: domain.ProductStatusActive,
	}, domain.User{ID: ws.CreatedBy})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// balances returns each POS account's balance on its normal side, in
// cents, for posted journals of one source key.
func (f posFixture) balances(t *testing.T, ws int, source string) map[string]int64 {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT a.code, SUM(CASE WHEN a.normal_side = 'debit' THEN l.debit_cents - l.credit_cents ELSE l.credit_cents - l.debit_cents END)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted AND j.source_key = $2
		GROUP BY a.code`, ws, source)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var code string
		var cents int64
		if err := rows.Scan(&code, &cents); err != nil {
			t.Fatal(err)
		}
		out[code] = cents
	}
	return out
}

func (f posFixture) sides(t *testing.T, ws int, source string) (debit, credit int64) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(l.debit_cents), 0)::bigint, COALESCE(SUM(l.credit_cents), 0)::bigint
		FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.source_key = $2 AND j.posted`, ws, source).Scan(&debit, &credit); err != nil {
		t.Fatal(err)
	}
	return debit, credit
}

func (f posFixture) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// #536: $18 net, $0.90 tax, $20 handed over, $1.10 change. The books and
// the drawer both rise by the $18.90 kept.
func TestPOSJournalCashWithChange(t *testing.T) {
	f := newPOSFixture(t, "cash")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 5); err != nil {
		t.Fatal(err)
	}
	soap := f.product(t, f.ws, "SOAP", 9, 3.75)
	before, err := NewCashDrawerStore(f.repos).Read(ctx, f.ws.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "pos-536",
		Items: []domain.OrderItem{{ProductID: soap.ID, Quantity: 2}}},
		[]domain.InvoicePayment{{Amount: 18.90, Method: domain.PayCash, Note: "Cash handed over $20.00, change $1.10"}}, f.actor.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf("pos-sale:%d", o.ID)
	b := f.balances(t, f.ws.ID, source)
	if b["1100"] != 1890 || b["4090"] != 1800 || b["2130"] != 90 || b["5100"] != 750 || b["1160"] != -750 {
		t.Fatalf("journal balances %v", b)
	}
	if d, c := f.sides(t, f.ws.ID, source); d != 2640 || c != 2640 {
		t.Errorf("sides %d / %d", d, c)
	}
	after, err := NewCashDrawerStore(f.repos).Read(ctx, f.ws.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	cash := func(d domain.CashDrawer) int64 {
		for _, tn := range d.Tenders {
			if tn.Method == domain.PayCash {
				return tn.Receipts
			}
		}
		return 0
	}
	if cash(after)-cash(before) != 1890 {
		t.Errorf("drawer cash rose by %d, want 1890", cash(after)-cash(before))
	}
	var by int64
	if err := f.pool.QueryRow(ctx, `SELECT COALESCE(posted_by, 0) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`,
		f.ws.ID, source).Scan(&by); err != nil || by != int64(f.actor.ID) {
		t.Errorf("posted_by %d: %v", by, err)
	}

	// A retry with the same one-time key leaves one sale and one journal.
	_, err = f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "pos-536",
		Items: []domain.OrderItem{{ProductID: soap.ID, Quantity: 2}}},
		[]domain.InvoicePayment{{Amount: 18.90, Method: domain.PayCash}}, f.actor.ID, f.day)
	var placed *ErrAlreadyPlaced
	if !errors.As(err, &placed) || placed.ID != o.ID {
		t.Fatalf("retry: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'pos-sale:%'`, f.ws.ID); n != 1 {
		t.Errorf("%d sale journals after a retry", n)
	}
}

// #571's figures through the counter: $1,284 tax-free, $500 cash, $500
// Zelle and $284 card (the counter takes full payment today), $800 cost:
// $484 gross profit and $2,084 on each side.
func TestPOSJournalSplitTender(t *testing.T) {
	f := newPOSFixture(t, "split")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	crate := f.product(t, f.ws, "CRATE", 642, 400)
	o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "pos-571",
		Items: []domain.OrderItem{{ProductID: crate.ID, Quantity: 2}}},
		[]domain.InvoicePayment{{Amount: 500, Method: domain.PayCash}, {Amount: 500, Method: domain.PayZelle}, {Amount: 284, Method: domain.PayCard}},
		f.actor.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf("pos-sale:%d", o.ID)
	b := f.balances(t, f.ws.ID, source)
	if b["1100"] != 50000 || b["1141"] != 78400 || b["4090"] != 128400 || b["2130"] != 0 || b["5100"] != 80000 || b["1160"] != -80000 {
		t.Fatalf("journal balances %v", b)
	}
	if b["4090"]-b["5100"] != 48400 {
		t.Errorf("gross profit %d", b["4090"]-b["5100"])
	}
	if d, c := f.sides(t, f.ws.ID, source); d != 208400 || c != 208400 {
		t.Errorf("sides %d / %d, want 208400", d, c)
	}
}

// #571 with $284 still due: the receivable takes it. The counter can't
// take a partial payment yet (#571), so the sale is built in a
// transaction the way CreateSale builds it.
func TestPOSJournalAmountDue(t *testing.T) {
	f := newPOSFixture(t, "due")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	crate := f.product(t, f.ws, "CRATE", 642, 400)
	c, err := NewCustomerRepository(f.repos).Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, Company: "Rivera Wholesale", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	o, err := createOrder(ctx, tx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, CustomerID: c.ID, Items: []domain.OrderItem{{ProductID: crate.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	var invoiceID int
	if err := tx.QueryRow(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
		VALUES ($1, 1, $2, $3, $3, 1284, 'unpaid') RETURNING id`, f.ws.ID, o.ID, f.day).Scan(&invoiceID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []domain.InvoicePayment{{Amount: 500, Method: domain.PayCash, PaidOn: f.day}, {Amount: 500, Method: domain.PayZelle, PaidOn: f.day}} {
		if _, err := insertPayment(ctx, tx, f.ws.ID, invoiceID, p, f.actor.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := postSale(ctx, tx, f.ws.ID, o.ID, f.day, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf("pos-sale:%d", o.ID)
	b := f.balances(t, f.ws.ID, source)
	if b["1100"] != 50000 || b["1141"] != 50000 || b["1150"] != 28400 || b["4090"] != 128400 || b["5100"] != 80000 {
		t.Fatalf("journal balances %v", b)
	}
	if d, c := f.sides(t, f.ws.ID, source); d != 208400 || c != 208400 {
		t.Errorf("sides %d / %d, want 208400", d, c)
	}
}

// The journal and the sale are one: when the books can't post, nothing is
// sold. Mismatched items or payments leave no sale and no journal, and a
// sale can't use another shop's product.
func TestPOSJournalAtomic(t *testing.T) {
	f := newPOSFixture(t, "atomic")
	ctx := context.Background()
	tea := f.product(t, f.ws, "TEA", 4, 1.5)
	foreign := f.product(t, f.other, "TEA", 4, 1.5)
	stock := func() int {
		return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, tea.ID)
	}
	sale := func(token string, items []domain.OrderItem, pays []domain.InvoicePayment) error {
		_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: token, Items: items}, pays, f.actor.ID, f.day)
		return err
	}
	pay := func(dollars float64) []domain.InvoicePayment {
		return []domain.InvoicePayment{{Amount: dollars, Method: domain.PayCash}}
	}
	orders := func() int { return f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.ws.ID) }
	journals := func() int {
		return f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID)
	}

	if err := sale("pos-foreign", []domain.OrderItem{{ProductID: foreign.ID, Quantity: 1}}, pay(4)); !errors.Is(err, ErrNotFound) {
		t.Errorf("another shop's product: %v", err)
	}
	var total *ErrPaymentTotal
	if err := sale("pos-short", []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}, pay(3.99)); !errors.As(err, &total) {
		t.Errorf("payment one cent short: %v", err)
	}
	if orders() != 0 || journals() != 0 || stock() != 100 {
		t.Fatalf("refused sales left orders %d, journals %d, stock %d", orders(), journals(), stock())
	}

	// Archive the revenue account: the books refuse, so the sale fails whole.
	if err := sale("pos-first", []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}, pay(4)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE accounting_accounts SET active = false WHERE workspace_id = $1 AND code = '4090'`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := sale("pos-blocked", []domain.OrderItem{{ProductID: tea.ID, Quantity: 3}}, pay(12)); err == nil {
		t.Fatal("sale went through without its journal")
	}
	if orders() != 1 || journals() != 1 || stock() != 99 {
		t.Errorf("failed journal left orders %d, journals %d, stock %d", orders(), journals(), stock())
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.other.ID); n != 0 {
		t.Errorf("the other shop has %d journals", n)
	}
}
