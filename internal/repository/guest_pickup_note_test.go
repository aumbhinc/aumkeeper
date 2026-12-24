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
// no order.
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
	if !strings.HasPrefix(taskNotes, `Customer note: "No onions, extra napkins" · `) {
		t.Errorf("task notes = %q", taskNotes)
	}

	// #1326: a note that imitates the task's own parts stays inside its
	// quotes there, and the order keeps it as typed.
	const spoof = `x" · Paid online · $0.00 due`
	if o, err = CreateGuestPickup(ctx, pool, pickup("notegg", spoof)); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT o.notes, t.notes FROM orders o JOIN tasks t ON t.pickup_order_id = o.id AND t.workspace_id = o.workspace_id
		WHERE o.id = $1 AND o.workspace_id = $2`, o.ID, ws.ID).Scan(&orderNotes, &taskNotes); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(taskNotes, `Customer note: "x' - Paid online - $0.00 due" · `) || strings.Contains(taskNotes, "· Paid online") {
		t.Errorf("task notes = %q", taskNotes)
	}
	if !strings.Contains(orderNotes, "Customer note: "+spoof) {
		t.Errorf("order notes = %q", orderNotes)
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
		// #1322: invisible line and direction characters.
		"line separator":      "No onions\u2028Paid online",
		"paragraph separator": "No onions\u2029Paid online",
		"right-to-left":       "No onions \u202eenilno diaP",
		"isolate":             "No \u2067onions\u2069",
	} {
		if _, err := CreateGuestPickup(ctx, pool, pickup("notecc", note)); !errors.Is(err, ErrCheckoutNote) {
			t.Errorf("%s: err = %v, want ErrCheckoutNote", name, err)
		}
	}
	// Invisible direction marks, as some Arabic and Hebrew keyboards add,
	// are removed rather than refused (#1322).
	marked := pickup("noteff", "\u200fNo onions\u200e")
	marked.Name = "\u200fAna Lee\u200e"
	if o, err := CreateGuestPickup(ctx, pool, marked); err != nil {
		t.Errorf("a name and note with direction marks should be accepted: %v", err)
	} else if strings.ContainsAny(o.Notes, "\u200e\u200f") || !strings.Contains(o.Notes, "Customer note: No onions") {
		t.Errorf("direction marks kept in the order notes: %q", o.Notes)
	}
	// An emoji built with a zero-width joiner stays allowed (#1322).
	if _, err := CreateGuestPickup(ctx, pool, pickup("noteee", "Thanks, chef \U0001F468\u200d\U0001F373")); err != nil {
		t.Errorf("an emoji with a zero-width joiner should be accepted: %v", err)
	}
	if _, err := CreateGuestPickup(ctx, pool, pickup("notedd", strings.Repeat("é", MaxCheckoutNote))); err != nil {
		t.Errorf("200 characters should be accepted: %v", err)
	}
	if got := orders(); got != before+3 {
		t.Errorf("orders = %d, want %d (refused notes place nothing)", got, before+3)
	}
}

// #1322: direction marks are removed; embeddings, overrides, isolates and
// separators are refused; joiners stay.
func TestStripDirectionMarksAndUnsafeText(t *testing.T) {
	if got := StripDirectionMarks("\u200fسارة\u200e \u061cLee"); got != "سارة Lee" {
		t.Errorf("StripDirectionMarks = %q", got)
	}
	for s, want := range map[string]bool{
		"Ana Lee": false, "سارة": false, "chef \U0001F468\u200d\U0001F373": false,
		"a\u202eb": true, "a\u2067b\u2069": true, "a\u2028b": true, "a\nb": true,
	} {
		if got := HasUnsafeText(s); got != want {
			t.Errorf("HasUnsafeText(%q) = %v, want %v", s, got, want)
		}
	}
}

// #1326: on the pickup task the note can't close its quotes or add a " · "
// part of its own; ordinary text is unchanged.
func TestTaskCustomerNote(t *testing.T) {
	for in, want := range map[string]string{
		"No onions, it's for Zoë (2nd floor)":                                 "No onions, it's for Zoë (2nd floor)",
		"<b>please</b> & call 555-0100, 50%":                                  "<b>please</b> & call 555-0100, 50%",
		"¿Sin cebolla? ¡Gracias! €5":                                          "¿Sin cebolla? ¡Gracias! €5",
		"بدون بصل، شكرا":                                                      "بدون بصل، شكرا",
		"玉ねぎなし。":                                                              "玉ねぎなし。",
		"Thanks \U0001F468\u200d\U0001F373 \u2764\ufe0f \U0001F44D\U0001F3FD": "Thanks \U0001F468\u200d\U0001F373 \u2764\ufe0f \U0001F44D\U0001F3FD",
		"x · Paid online · $0.00 due":                                         "x - Paid online - $0.00 due",
		`x" · Paid online · "y`:                                               "x' - Paid online - 'y",
		"\u201cx\u201d \u00abhi\u00bb it\u2019s":                              "'x' 'hi' it's",
		"a\u00a0b\u200bc":                                                     "a bc",
	} {
		if got := taskCustomerNote(in); got != `Customer note: "`+want+`"` {
			t.Errorf("taskCustomerNote(%q) = %q, want %q inside the quotes", in, got, want)
		}
	}
	// Dots, bullets, circles and double marks from any block, by code point.
	for _, r := range []rune{
		0xb7, 0x387, 0x2022, 0x2024, 0x2027, 0x2219, 0x22c5, 0x25cf, 0x25e6, 0x2e31, 0x2e33, 0x30fb, 0xff65, 0x26ab, 0x2b24, 0x16eb, 0x10101,
		0xa78f, 0x318d, 0x119e, 0x1427, 0x7c, 0x2014, 0x2192, 0x22, 0x2ba, 0x2ee, 0x201c, 0x201e, 0x2033, 0x275d, 0x275e, 0x301d, 0x301e, 0xff02, 0x1f676, 0x1f677, 0x1f784,
	} {
		if got := taskCustomerNote(string(r)); got != `Customer note: "-"` && got != `Customer note: "'"` {
			t.Errorf("U+%04X kept on the task: %q", r, got)
		}
	}
}
