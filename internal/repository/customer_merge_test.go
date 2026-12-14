package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestCustomerMerge covers #437 against a real database: owner-reviewed
// duplicate suggestions, blockers, an atomic merge that keeps every total,
// stale previews, repeats and workspace isolation.
func TestCustomerMerge(t *testing.T) {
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
	a := newWorkspace(t, ctx, pool, "merge-a@example.test")
	b := newWorkspace(t, ctx, pool, "merge-b@example.test")

	customer := func(ws int, first, last, email, phone, level string, walkIn bool, notes string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, last_name, email, phone_number, price_level, is_walk_in, notes, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active') RETURNING id`, ws, first, last, email, phone, level, walkIn, notes).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	number := 0
	order := func(ws, customerID int, total float64, invoicePaid float64) int {
		t.Helper()
		number++
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, subtotal)
			VALUES ($1, $2, $3, CURRENT_DATE, 'fulfilled', $4, $4) RETURNING id`, ws, number, customerID, total).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if invoicePaid >= 0 {
			if _, err := pool.Exec(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, amount_paid)
				VALUES ($1, $2, $3, CURRENT_DATE, CURRENT_DATE, $4, $5)`, ws, number, id, total, invoicePaid); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}

	// Ana was entered twice: once by the owner, once by an online checkout
	// that typed her email (which online checkout never links).
	ana := customer(a.ID, "Ana", "Lee", "ana@example.test", "(555) 010-0100", "retail", false, "")
	guest := customer(a.ID, "Ana", "Lee", "", "555-010-0100", "retail", false,
		"Online pickup — pay when the order is ready\nEmail ana@example.test matches one of your customers, but it is not verified, so this order is not linked to them. Phone: 555-010-0100")
	wholesale := customer(a.ID, "Bo", "Tran", "bo@example.test", "555-777-1234", "wholesale", false, "")
	boRetail := customer(a.ID, "Bo", "Tran", "", "", "retail", false, "")
	walkIn := customer(a.ID, "Walk-in", "", "", "", "retail", true, "")
	other := customer(b.ID, "Ana", "Lee", "ana@example.test", "(555) 010-0100", "retail", false, "")

	order(a.ID, ana, 40, 40)      // paid
	order(a.ID, ana, 25, -1)      // not invoiced
	order(a.ID, guest, 12.5, 2.5) // $10 owed
	order(b.ID, other, 99, -1)
	if _, err := pool.Exec(ctx, `INSERT INTO customer_documents (workspace_id, customer_id, kind, content_type, data, size)
		VALUES ($1, $2, 'other', 'application/pdf', '\x25504446', 4)`, a.ID, guest); err != nil {
		t.Fatal(err)
	}

	pairs, err := FindDuplicateCustomers(ctx, pool, a.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := map[[2]int]string{}
	for _, p := range pairs {
		found[[2]int{p.A.ID, p.B.ID}] = strings.Join(p.Reasons, ",")
		if p.A.ID == walkIn || p.B.ID == walkIn || p.A.ID == other || p.B.ID == other {
			t.Errorf("unexpected pair %d/%d", p.A.ID, p.B.ID)
		}
	}
	if got := found[[2]int{ana, guest}]; got != "email,name,phone" {
		t.Errorf("Ana's records matched on %q, want email,name,phone", got)
	}
	if got := found[[2]int{wholesale, boRetail}]; got != "name" {
		t.Errorf("Bo's records matched on %q, want name", got)
	}

	// Blockers: price levels, the walk-in record, the same record twice.
	if p, err := PreviewCustomerMerge(ctx, pool, a.ID, wholesale, boRetail); err != nil || len(p.Blockers) == 0 {
		t.Errorf("different price levels: blockers %v, err %v", p.Blockers, err)
	}
	if p, err := PreviewCustomerMerge(ctx, pool, a.ID, ana, walkIn); err != nil || len(p.Blockers) == 0 {
		t.Errorf("walk-in: blockers %v, err %v", p.Blockers, err)
	}
	if _, err := PreviewCustomerMerge(ctx, pool, a.ID, ana, ana); !errors.Is(err, ErrMergeBlocked) {
		t.Errorf("same record: %v", err)
	}
	// Another workspace's customer can't be previewed or merged.
	if _, err := PreviewCustomerMerge(ctx, pool, a.ID, ana, other); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace preview: %v", err)
	}
	if _, err := MergeCustomers(ctx, pool, b.ID, other, guest, 0, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace merge: %v", err)
	}
	blocked, _ := PreviewCustomerMerge(ctx, pool, a.ID, wholesale, boRetail)
	if _, err := MergeCustomers(ctx, pool, a.ID, wholesale, boRetail, 0, blocked.Version); !errors.Is(err, ErrMergeBlocked) {
		t.Errorf("blocked merge: %v", err)
	}

	preview, err := PreviewCustomerMerge(ctx, pool, a.ID, ana, guest)
	if err != nil || len(preview.Blockers) > 0 {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	if preview.Keep.Orders != 2 || preview.Drop.Orders != 1 || preview.Drop.BalanceCents != 1000 || preview.Drop.Documents != 1 {
		t.Errorf("preview counts: keep %+v drop %+v", preview.Keep, preview.Drop)
	}

	// A change after the preview makes it stale; nothing moves.
	time.Sleep(2 * time.Millisecond)
	if _, err := pool.Exec(ctx, `UPDATE customers SET notes = notes || ' (edited)', updated_at = NOW() WHERE id = $1`, guest); err != nil {
		t.Fatal(err)
	}
	if _, err := MergeCustomers(ctx, pool, a.ID, ana, guest, 1, preview.Version); !errors.Is(err, ErrMergeChanged) {
		t.Fatalf("stale preview: %v", err)
	}
	var guestOrders int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE customer_id = $1`, guest).Scan(&guestOrders); err != nil || guestOrders != 1 {
		t.Fatalf("a refused merge moved orders: %d, %v", guestOrders, err)
	}

	preview, _ = PreviewCustomerMerge(ctx, pool, a.ID, ana, guest)
	owner := 1
	res, err := MergeCustomers(ctx, pool, a.ID, ana, guest, owner, preview.Version)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if res.OrdersMoved != 1 || res.DocsMoved != 1 || res.AlreadyMerged {
		t.Errorf("result %+v", res)
	}
	kept, err := PreviewCustomerMerge(ctx, pool, a.ID, ana, wholesale)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Keep.Orders != 3 || kept.Keep.OrderTotalCents != 7750 || kept.Keep.BalanceCents != 1000 || kept.Keep.Documents != 1 {
		t.Errorf("kept customer after merge: %+v", kept.Keep)
	}
	var notes, email string
	if err := pool.QueryRow(ctx, `SELECT notes, email FROM customers WHERE id = $1`, ana).Scan(&notes, &email); err != nil {
		t.Fatal(err)
	}
	if email != "ana@example.test" || !strings.Contains(notes, "Merged customer #") || !strings.Contains(notes, "matches one of your customers") {
		t.Errorf("kept customer details: email %q notes %q", email, notes)
	}
	var gone int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM customers WHERE id = $1`, guest).Scan(&gone); err != nil || gone != 0 {
		t.Errorf("merged customer still exists: %d, %v", gone, err)
	}
	var by int
	if err := pool.QueryRow(ctx, `SELECT merged_by FROM customer_merges WHERE workspace_id = $1 AND merged_customer_id = $2`, a.ID, guest).Scan(&by); err != nil || by != owner {
		t.Errorf("merge record: by %d, %v", by, err)
	}

	// Repeating the same merge (a double submit) reports it, changing nothing.
	again, err := MergeCustomers(ctx, pool, a.ID, ana, guest, owner, preview.Version)
	if err != nil || !again.AlreadyMerged {
		t.Errorf("repeat: %+v, %v", again, err)
	}
	// The other workspace is untouched.
	var otherOrders int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE customer_id = $1`, other).Scan(&otherOrders); err != nil || otherOrders != 1 {
		t.Errorf("other workspace orders: %d, %v", otherOrders, err)
	}
}
