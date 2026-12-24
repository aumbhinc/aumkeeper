package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test (#460): runs only when TEST_DATABASE_URL points at a
// disposable database with migrations applied.
func TestSupportCasesIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repos := New(pool)
	repo := NewSupportRepository(repos)
	a := newWorkspace(t, ctx, pool, "support-a@example.test")
	b := newWorkspace(t, ctx, pool, "support-b@example.test")
	owner, bOwner := a.CreatedBy, b.CreatedBy
	member, err := NewAccountRepository(repos).UpsertUser(ctx, "support-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", a.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	outsider, err := NewAccountRepository(repos).UpsertUser(ctx, "support-outsider@example.test")
	if err != nil {
		t.Fatal(err)
	}

	newID := func(q string, args ...any) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, q, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	custA := newID(`INSERT INTO customers (workspace_id, first_name, last_name, status) VALUES ($1, 'Ana', 'Lee', 'active') RETURNING id`, a.ID)
	custA2 := newID(`INSERT INTO customers (workspace_id, first_name, last_name, status) VALUES ($1, 'Bo', 'Tran', 'active') RETURNING id`, a.ID)
	custB := newID(`INSERT INTO customers (workspace_id, first_name, last_name, status) VALUES ($1, 'Cy', 'Ng', 'active') RETURNING id`, b.ID)
	orderA := newID(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, subtotal)
		VALUES ($1, 1, $2, CURRENT_DATE, 'fulfilled', 25, 25) RETURNING id`, a.ID, custA)
	orderB := newID(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, subtotal)
		VALUES ($1, 1, $2, CURRENT_DATE, 'fulfilled', 9, 9) RETURNING id`, b.ID, custB)
	inv := newID(`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, amount_paid)
		VALUES ($1, 1, $2, CURRENT_DATE, CURRENT_DATE, 25, 10) RETURNING id`, a.ID, orderA)
	exec(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method) VALUES ($1, $2, CURRENT_DATE, 10, 'cash')`, a.ID, inv)
	exec(`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, CURRENT_DATE, 'income', 'Sales', 'Sale', 10)`, a.ID)
	prod := newID(`INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity) VALUES ($1, 'SAF', 'Saffron', 10, 4, 5) RETURNING id`, a.ID)
	exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason) VALUES ($1, $2, 5, 5, 'opening')`, a.ID, prod)

	// money fingerprints every row that holds sales, payments, ledger or
	// stock for the workspace.
	money := func(ws int) string {
		t.Helper()
		var parts []string
		for _, table := range []string{"orders", "invoices", "invoice_payments", "ledger_entries", "products", "stock_movements", "accounting_journals", "cash_drawer_movements"} {
			var h string
			if err := pool.QueryRow(ctx, `SELECT COALESCE(md5(string_agg(x::text, '|' ORDER BY x.id)), '') FROM `+table+` x WHERE x.workspace_id = $1`, ws).Scan(&h); err != nil {
				t.Fatal(err)
			}
			parts = append(parts, table+"="+h)
		}
		return strings.Join(parts, ";")
	}

	// Open from a sale: the customer comes from the sale.
	due := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	fromSale, err := repo.Open(ctx, a.ID, member.ID, SupportOpen{OrderID: orderA, Kind: domain.SupportWarranty, Subject: "  Grinder stopped  ", Details: "Bought last week", Due: &due})
	if err != nil {
		t.Fatalf("open from sale: %v", err)
	}
	c, events, err := repo.Get(ctx, a.ID, fromSale)
	if err != nil || c.CustomerID != custA || c.CustomerName != "Ana Lee" || c.OrderID != orderA || c.OrderCode() != "ORD-0001" ||
		c.Subject != "Grinder stopped" || c.Status != domain.SupportOpen || c.Due == nil || c.OpenedByName == "" || len(events) != 1 || events[0].Kind != "opened" {
		t.Fatalf("case from sale: %+v %+v %v", c, events, err)
	}
	// Open from a customer, no sale.
	fromCustomer, err := repo.Open(ctx, a.ID, owner, SupportOpen{CustomerID: custA, Kind: domain.SupportQuestion, Subject: "Do you restock saffron?"})
	if err != nil {
		t.Fatalf("open from customer: %v", err)
	}
	if c, _, _ := repo.Get(ctx, a.ID, fromCustomer); c.OrderID != 0 || c.CustomerID != custA {
		t.Fatalf("case from customer: %+v", c)
	}
	// Bad input and mismatches change nothing.
	for name, in := range map[string]SupportOpen{
		"no link":         {Kind: domain.SupportQuestion, Subject: "x"},
		"no subject":      {CustomerID: custA, Kind: domain.SupportQuestion, Subject: "  "},
		"bad kind":        {CustomerID: custA, Kind: "refund", Subject: "x"},
		"too long":        {CustomerID: custA, Kind: domain.SupportQuestion, Subject: strings.Repeat("x", 201)},
		"sale not theirs": {CustomerID: custA2, OrderID: orderA, Kind: domain.SupportReturn, Subject: "x"},
	} {
		if _, err := repo.Open(ctx, a.ID, owner, in); !errors.Is(err, ErrSupportInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another business's customer or sale cannot be linked.
	if _, err := repo.Open(ctx, a.ID, owner, SupportOpen{CustomerID: custB, Kind: domain.SupportQuestion, Subject: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace customer: %v", err)
	}
	if _, err := repo.Open(ctx, a.ID, owner, SupportOpen{OrderID: orderB, Kind: domain.SupportQuestion, Subject: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace sale: %v", err)
	}
	// Someone who is not in the workspace is refused.
	if _, err := repo.Open(ctx, a.ID, outsider.ID, SupportOpen{CustomerID: custA, Kind: domain.SupportQuestion, Subject: "x"}); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("outsider open: %v", err)
	}
	if _, err := repo.Open(ctx, a.ID, 0, SupportOpen{CustomerID: custA, Kind: domain.SupportQuestion, Subject: "x"}); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("no user open: %v", err)
	}
	if n := countRows(t, ctx, pool, "SELECT count(*) FROM support_cases WHERE workspace_id = $1", a.ID); n != 2 {
		t.Fatalf("cases after refusals: %d", n)
	}

	// A member adds a private note; an outsider cannot.
	if err := repo.AddNote(ctx, a.ID, member.ID, fromSale, "Customer was upset on the phone"); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddNote(ctx, a.ID, outsider.ID, fromSale, "x"); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("outsider note: %v", err)
	}
	if err := repo.AddNote(ctx, a.ID, member.ID, fromSale, "   "); !errors.Is(err, ErrSupportInvalid) {
		t.Errorf("empty note: %v", err)
	}

	// Members cannot assign, mark waiting, resolve or reopen.
	if err := repo.Assign(ctx, a.ID, member.ID, fromSale, member.ID, nil); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("member assign: %v", err)
	}
	if err := repo.SetWaiting(ctx, a.ID, member.ID, fromSale, true); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("member waiting: %v", err)
	}
	if err := repo.Resolve(ctx, a.ID, member.ID, fromSale, "done"); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("member resolve: %v", err)
	}
	if err := repo.Reopen(ctx, a.ID, member.ID, fromSale, ""); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("member reopen: %v", err)
	}
	if c, _, _ := repo.Get(ctx, a.ID, fromSale); c.Status != domain.SupportOpen || c.AssigneeID != 0 {
		t.Fatalf("a member changed the case: %+v", c)
	}

	// The owner assigns it to the member and changes the due date.
	newDue := due.AddDate(0, 0, 5)
	if err := repo.Assign(ctx, a.ID, owner, fromSale, member.ID, &newDue); err != nil {
		t.Fatal(err)
	}
	if err := repo.Assign(ctx, a.ID, owner, fromSale, member.ID, &newDue); err != nil { // repeat: no new history
		t.Fatal(err)
	}
	if err := repo.Assign(ctx, a.ID, owner, fromSale, bOwner, nil); !errors.Is(err, ErrSupportInvalid) {
		t.Errorf("assign to someone from another business: %v", err)
	}
	c, events, _ = repo.Get(ctx, a.ID, fromSale)
	if c.AssigneeID != member.ID || c.AssigneeName == "" || c.Due == nil || !c.Due.Equal(newDue) {
		t.Fatalf("assigned: %+v", c)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	if got := strings.Join(kinds, ","); got != "opened,note,assigned,due" {
		t.Fatalf("history after assign: %s", got)
	}
	mine, err := repo.List(ctx, a.ID, SupportFilter{AssigneeID: member.ID})
	if err != nil || len(mine) != 1 || mine[0].ID != fromSale {
		t.Fatalf("assigned list: %+v %v", mine, err)
	}

	// Waiting on the customer, then back to open.
	if err := repo.SetWaiting(ctx, a.ID, owner, fromSale, true); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := repo.Get(ctx, a.ID, fromSale); c.Status != domain.SupportWaiting || !c.IsOpen() {
		t.Fatalf("waiting: %+v", c)
	}

	// Resolving records the result and changes no sale, payment, ledger or stock row.
	before := money(a.ID)
	if err := repo.Resolve(ctx, a.ID, owner, fromSale, "Swapped the grinder"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Resolve(ctx, a.ID, owner, fromSale, "again"); !errors.Is(err, ErrSupportResolved) {
		t.Errorf("resolve twice: %v", err)
	}
	if after := money(a.ID); after != before {
		t.Fatalf("resolving changed money rows:\n%s\n%s", before, after)
	}
	c, _, _ = repo.Get(ctx, a.ID, fromSale)
	if c.Status != domain.SupportResolved || c.ResolvedAt == nil || c.Resolution != "Swapped the grinder" || c.ResolvedByName == "" || c.IsOpen() {
		t.Fatalf("resolved: %+v", c)
	}
	firstResolved := *c.ResolvedAt
	if err := repo.Assign(ctx, a.ID, owner, fromSale, 0, nil); !errors.Is(err, ErrSupportResolved) {
		t.Errorf("assign resolved case: %v", err)
	}
	if open, _ := repo.List(ctx, a.ID, SupportFilter{}); len(open) != 1 || open[0].ID != fromCustomer {
		t.Fatalf("open list: %+v", open)
	}
	if done, _ := repo.List(ctx, a.ID, SupportFilter{Status: domain.SupportResolved}); len(done) != 1 || done[0].ID != fromSale {
		t.Fatalf("resolved list: %+v", done)
	}
	if all, _ := repo.List(ctx, a.ID, SupportFilter{Status: "all"}); len(all) != 2 {
		t.Fatalf("all list: %d", len(all))
	}

	// Reopen keeps every entry and the time it was first resolved.
	if err := repo.Reopen(ctx, a.ID, owner, fromCustomer, ""); !errors.Is(err, ErrSupportNotResolved) {
		t.Errorf("reopen an open case: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := repo.Reopen(ctx, a.ID, owner, fromSale, "Grinder failed again"); err != nil {
		t.Fatal(err)
	}
	if after := money(a.ID); after != before {
		t.Fatalf("reopening changed money rows")
	}
	c, events, _ = repo.Get(ctx, a.ID, fromSale)
	if c.Status != domain.SupportOpen || c.ResolvedAt != nil || c.ReopenedCount != 1 || c.ReopenedAt == nil || c.AssigneeID != member.ID {
		t.Fatalf("reopened: %+v", c)
	}
	kinds = nil
	var resolvedAt, reopenedAt time.Time
	for _, e := range events {
		kinds = append(kinds, e.Kind)
		switch e.Kind {
		case "resolved":
			resolvedAt = e.CreatedAt
		case "reopened":
			reopenedAt = e.CreatedAt
		}
	}
	if got := strings.Join(kinds, ","); got != "opened,note,assigned,due,waiting,resolved,reopened" {
		t.Fatalf("history after reopen: %s", got)
	}
	if !resolvedAt.Equal(firstResolved) || !reopenedAt.After(resolvedAt) {
		t.Fatalf("timestamps: resolved %v (case said %v), reopened %v", resolvedAt, firstResolved, reopenedAt)
	}
	if err := repo.Resolve(ctx, a.ID, owner, fromSale, "Refund agreed at the counter"); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := repo.Get(ctx, a.ID, fromSale); c.ReopenedCount != 1 || c.Resolution != "Refund agreed at the counter" {
		t.Fatalf("resolved again: %+v", c)
	}

	// Another business sees nothing and can change nothing.
	if list, err := repo.List(ctx, b.ID, SupportFilter{Status: "all"}); err != nil || len(list) != 0 {
		t.Fatalf("other workspace list: %+v %v", list, err)
	}
	if _, _, err := repo.Get(ctx, b.ID, fromSale); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace get: %v", err)
	}
	if err := repo.AddNote(ctx, b.ID, bOwner, fromSale, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace note: %v", err)
	}
	if err := repo.Assign(ctx, b.ID, bOwner, fromSale, bOwner, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace assign: %v", err)
	}
	if err := repo.Reopen(ctx, b.ID, bOwner, fromSale, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace reopen: %v", err)
	}
	if err := repo.Resolve(ctx, b.ID, bOwner, fromCustomer, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace resolve: %v", err)
	}
	// A's owner, using B's workspace id, is not a member there.
	if _, err := repo.Open(ctx, b.ID, owner, SupportOpen{CustomerID: custB, Kind: domain.SupportQuestion, Subject: "x"}); !errors.Is(err, ErrSupportForbidden) {
		t.Errorf("A owner in B: %v", err)
	}
	if people, _ := repo.People(ctx, b.ID); len(people) != 1 || people[0].UserID != bOwner {
		t.Errorf("B people: %+v", people)
	}

	// If the customer is gone (deleted), the case
	// keeps the name saved when it was opened.
	if _, err := pool.Exec(ctx, `UPDATE support_cases SET customer_id = NULL WHERE id = $1`, fromCustomer); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := repo.Get(ctx, a.ID, fromCustomer); c.CustomerID != 0 || c.CustomerName != "Ana Lee" {
		t.Fatalf("customer gone: %+v", c)
	}
}

func countRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSupportCasesFollowMerge: merging two customers moves their cases.
func TestSupportCasesFollowMerge(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "support-merge@example.test")
	repo := NewSupportRepository(New(pool))
	var keep, drop int
	for _, p := range []*int{&keep, &drop} {
		if err := pool.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, last_name, status) VALUES ($1, 'Ana', 'Lee', 'active') RETURNING id`, ws.ID).Scan(p); err != nil {
			t.Fatal(err)
		}
	}
	id, err := repo.Open(ctx, ws.ID, ws.CreatedBy, SupportOpen{CustomerID: drop, Kind: domain.SupportComplaint, Subject: "Late delivery"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := PreviewCustomerMerge(ctx, pool, ws.ID, keep, drop)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MergeCustomers(ctx, pool, ws.ID, keep, drop, ws.CreatedBy, p.Version); err != nil {
		t.Fatal(err)
	}
	if c, _, err := repo.Get(ctx, ws.ID, id); err != nil || c.CustomerID != keep {
		t.Fatalf("case after merge: %+v %v", c, err)
	}
}

// TestSupportNotesStayPrivate: only the support repository (and the owner's
// own data export) reads case notes, so no customer page, document, statement
// or email can show them.
func TestSupportNotesStayPrivate(t *testing.T) {
	allowed := map[string]bool{"support_repo.go": true, "workspace_data_export.go": true}
	roots := []string{"../../internal", "../../api", "../../cmd"}
	for _, root := range roots {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || strings.HasSuffix(path, "_test.go") || !strings.HasSuffix(path, ".go") {
				return nil
			}
			raw, _ := os.ReadFile(path)
			if strings.Contains(string(raw), "support_case_events") && !allowed[filepath.Base(path)] {
				t.Errorf("%s reads support case notes; they are staff-only", path)
			}
			return nil
		})
	}
}
