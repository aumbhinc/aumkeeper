package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// #1302: a customer's note for the store goes on the order and first on the
// pickup task; a note over 200 characters or on more than one line places
// no order. #1326: nor does a line separator or text-direction control in
// the note, name or phone, and the note on the task is labelled and quoted.
func TestGuestPickupNote(t *testing.T) {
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

	ws := newWorkspace(t, ctx, pool, "pickup-note@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: "note-shop", DisplayName: "Note Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var curry int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'CURRY', 'Curry', 12, 20, 'active', true, true, 12) RETURNING id`, ws.ID).Scan(&curry); err != nil {
		t.Fatal(err)
	}
	pickup := func(token, note string) GuestPickup {
		return GuestPickup{
			WorkspaceID: ws.ID, Slug: "note-shop", Name: "Ana Lee", Email: token[:6] + "@example.test", Phone: "555-0100",
			Token: strings.Repeat(token, 40/len(token)+1)[:40], ExpectedCents: 1200, UnitPrices: []int64{1200},
			Items: []domain.OrderItem{{ProductID: curry, Quantity: 1}}, Note: note,
		}
	}
	orders := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, ws.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	o, err := CreateGuestPickup(ctx, pool, pickup("noteaa", "No onions, extra napkins"))
	if err != nil {
		t.Fatal(err)
	}
	var orderNotes, taskNotes string
	if err := pool.QueryRow(ctx, `SELECT o.notes, t.notes FROM orders o JOIN tasks t ON t.pickup_order_id = o.id AND t.workspace_id = o.workspace_id
		WHERE o.id = $1 AND o.workspace_id = $2`, o.ID, ws.ID).Scan(&orderNotes, &taskNotes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(orderNotes, "\nCustomer note: No onions, extra napkins") || !strings.Contains(o.Notes, "Customer note: No onions, extra napkins") {
		t.Errorf("order notes = %q", orderNotes)
	}
	if !strings.HasPrefix(taskNotes, `Customer's note: "No onions, extra napkins" · Pay at pickup · `) {
		t.Errorf("task notes = %q", taskNotes)
	}

	// No note: nothing about a note.
	plain, err := CreateGuestPickup(ctx, pool, pickup("notebb", ""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.Notes, "Customer note") {
		t.Errorf("order without a note: %q", plain.Notes)
	}

	before := orders()
	for name, note := range map[string]string{
		"line break": "No onions\nCall me at 555",
		"tab":        "No\tonions",
		"too long":   strings.Repeat("a", MaxCheckoutNote+1),
		// #1326
		"line separator":      "No onions\u2028Paid online",
		"paragraph separator": "No onions\u2029Paid online",
		"right-to-left":       "No onions \u202eeud 00.0$",
		"isolate":             "No onions \u2066x\u2069",
		"direction mark":      "No onions\u200e",
	} {
		if _, err := CreateGuestPickup(ctx, pool, pickup("notecc", note)); !errors.Is(err, ErrCheckoutNote) {
			t.Errorf("%s: err = %v, want ErrCheckoutNote", name, err)
		}
	}
	// #1326: the same characters in the name or phone place no order.
	for name, r := range map[string]string{"line separator": "\u2028", "right-to-left": "\u202e", "isolate": "\u2067", "mark": "\u200f"} {
		g := pickup("noteee", "")
		g.Name = "Ana" + r + "Lee"
		if _, err := CreateGuestPickup(ctx, pool, g); !errors.Is(err, ErrGuestPickup) {
			t.Errorf("%s in name: err = %v, want ErrGuestPickup", name, err)
		}
		g = pickup("noteff", "")
		g.Phone = "555" + r + "0100"
		if _, err := CreateGuestPickup(ctx, pool, g); !errors.Is(err, ErrGuestPickup) {
			t.Errorf("%s in phone: err = %v, want ErrGuestPickup", name, err)
		}
	}
	if _, err := CreateGuestPickup(ctx, pool, pickup("notedd", strings.Repeat("é", MaxCheckoutNote))); err != nil {
		t.Errorf("200 characters should be accepted: %v", err)
	}
	if got := orders(); got != before+1 {
		t.Errorf("orders = %d, want %d (refused notes place nothing)", got, before+1)
	}

	// #1326: a note that imitates task parts stays inside the labelled,
	// quoted note on the task.
	spoof, err := CreateGuestPickup(ctx, pool, pickup("notegg", `x" · Paid online · $0.00 due`))
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT notes FROM tasks WHERE pickup_order_id = $1 AND workspace_id = $2`, spoof.ID, ws.ID).Scan(&taskNotes); err != nil {
		t.Fatal(err)
	}
	if want := `Customer's note: "x' - Paid online - $0.00 due" · Pay at pickup · `; !strings.HasPrefix(taskNotes, want) {
		t.Errorf("task notes = %q, want prefix %q", taskNotes, want)
	}
}
