package success_test

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/success"
)

// Imported or prepared records can be older than the business. A time before
// registration is not a duration: it is not recorded (#1671). Rolled back.
func TestTimesBeforeRegistrationAreNotRecorded(t *testing.T) {
	trackFrom(t, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	pool := testPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	created := time.Date(2001, 6, 4, 9, 0, 0, 0, time.UTC)
	before := created.Add(-2 * time.Hour)
	var ws, customer, order, invoice int64
	must(t, tx.QueryRow(ctx, `INSERT INTO workspaces (name, created_at) VALUES ('Imported', $1) RETURNING id`, created).Scan(&ws))
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := tx.Exec(ctx, sql, args...)
		must(t, err)
	}
	exec(`INSERT INTO products (workspace_id, sku, name, price, status, created_at) VALUES ($1, 'P', 'P', 5, 'active', $2)`, ws, before)
	exec(`INSERT INTO growth_conversion_events (workspace_id, event_type, occurred_at) VALUES ($1, 'went_online', $2)`, ws, before)
	must(t, tx.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'C', 'before@example.test', 'active', 'retail') RETURNING id`, ws).Scan(&customer))
	must(t, tx.QueryRow(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, created_at, updated_at)
		VALUES ($1, 1, $2, $3::timestamptz::date, 'fulfilled', 5, $3, $3) RETURNING id`, ws, customer, before).Scan(&order))
	must(t, tx.QueryRow(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
		VALUES ($1, 1, $2, $3::timestamptz::date, $3::timestamptz::date, 5, 'unpaid') RETURNING id`, ws, order, before).Scan(&invoice))
	exec(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method, created_at)
		VALUES ($1, $2, $3::timestamptz::date, 5, 'cash', $3)`, ws, invoice, before)

	list, err := success.LoadAll(ctx, tx, created.Add(time.Hour))
	must(t, err)
	found := false
	for _, c := range list {
		if c.WorkspaceID != ws {
			continue
		}
		found = true
		if p, o, s := c.Times(); p != "not recorded" || o != "not recorded" || s != "not recorded" {
			t.Errorf("card: %q, %q, %q", p, o, s)
		}
	}
	if !found {
		t.Fatal("business not loaded")
	}
	weeks, err := success.Weekly(ctx, tx, created.Add(time.Hour))
	must(t, err)
	if len(weeks) != 1 {
		t.Fatalf("weeks: %+v", weeks)
	}
	untimed := success.Step{Reached: 1}
	if w := weeks[0]; w.Product != untimed || w.Online != untimed || w.PaidSale != untimed || w.WithinTarget != 0 {
		t.Errorf("week: %+v", w)
	}
}
