package repository

// Invoiced orders in the ledger (#590), against a real database. An online
// pickup order is the invoiced order a shop sees most: stock leaves when it
// is placed, the invoice books the sale and its cost, the payment books the
// money. A refund reverses exactly those journals, a voided invoice takes
// its sale and cost back out, and after each step revenue, tenders,
// receivables, inventory and cost of goods tie to the documents to the cent.

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

var invoicedCodes = []string{"4090", "1141", "1150", "1160", "5100", "5190"}

func (f posFixture) codeBalances(t *testing.T, ws int) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, c := range invoicedCodes {
		out[c] = f.codeBalance(t, ws, c)
	}
	return out
}

// wantDelta checks that each account moved by exactly want (zero when absent)
// since before.
func (f posFixture) wantDelta(t *testing.T, ws int, before map[string]int64, want map[string]int64, when string) map[string]int64 {
	t.Helper()
	now := f.codeBalances(t, ws)
	for _, c := range invoicedCodes {
		if got := now[c] - before[c]; got != want[c] {
			t.Errorf("%s: account %s moved %d cents, want %d", when, c, got, want[c])
		}
	}
	f.booksBalanceAsOf(t, domain.Workspace{ID: ws, CreatedBy: f.ws.CreatedBy}, time.Now().UTC().Truncate(24*time.Hour), when)
	return now
}

func TestInvoicedOrderJournalsTieToDocuments(t *testing.T) {
	f := newPOSFixture(t, "invoiced")
	ctx := context.Background()
	pool := f.pool
	today := time.Now().UTC().Truncate(24 * time.Hour)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	slug := "inv-" + suffix
	if err := SaveStorefront(ctx, pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Inv", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Tea sells for $5.00 and cost $2.00.
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 2, 40, 'active', true, true, 5) RETURNING id`, f.ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	stock := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, tea).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	flow := NewPickupWorkflowRepository(New(pool))
	invoices := NewInvoiceRepository(f.repos)
	actor := domain.User{ID: f.ws.CreatedBy}
	placed := 0
	// place puts in an order for two teas ($10.00, cost $4.00) and takes it
	// to ready.
	place := func() domain.Order {
		t.Helper()
		placed++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee",
			Email: "ana-" + suffix + "@example.test", Phone: "555-0100", Token: fmt.Sprintf("invoiced-order-token-%s-%03d", suffix, placed),
			ExpectedCents: 1000, UnitPrices: []int64{500}, Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		for v, action := range []string{"accept", "prepare", "ready"} {
			a := PickupAction{Action: action, Version: v, EventKey: fmt.Sprintf("inv-%s-%d-%s", suffix, o.ID, action), Actor: actor, EstimateMinutes: 10}
			if _, err := flow.Transition(ctx, f.ws.ID, o.ID, a); err != nil {
				t.Fatalf("order %d %s: %v", o.ID, action, err)
			}
		}
		return o
	}
	refund := func(o domain.Order, token string, qty int, restock bool) {
		t.Helper()
		got, err := f.orders.Get(ctx, f.ws.ID, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := domain.SaleReversal{Token: token + "-" + suffix, Kind: domain.SaleRefund, Date: today, Reason: "Invoiced test", Quote: true,
			Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: qty, Restock: restock}}}
		q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, actor, r)
		if err != nil {
			t.Fatalf("quote %s: %v", token, err)
		}
		r.Quote, r.Confirmation = false, q.Confirmation
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, actor, r); err != nil {
			t.Fatalf("refund %s: %v", token, err)
		}
	}
	journals := func(source string) int {
		t.Helper()
		return f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted AND source_key = $2`, f.ws.ID, source)
	}
	books := f.codeBalances(t, f.ws.ID)

	// 1. Placed and ready: stock is held, nothing is in the books yet.
	paid := place()
	if stock() != 38 {
		t.Fatalf("stock after placing: %d, want 38", stock())
	}
	books = f.wantDelta(t, f.ws.ID, books, nil, "placed")

	// 2. Invoiced: the sale and its cost. Paid by card and collected: the
	// money moves out of receivables.
	inv, err := invoices.Create(ctx, f.ws.ID, paid.ID, today, today)
	if err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"4090": 1000, "1150": 1000, "5100": 400, "1160": -400}, "invoiced")
	if journals(invoiceCostSource(inv.ID)) != 1 {
		t.Fatalf("invoice %d has no cost journal", inv.ID)
	}
	if _, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 10, Method: domain.PayCard}, f.ws.CreatedBy); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Transition(ctx, f.ws.ID, paid.ID, PickupAction{Action: "collect", Version: 3, EventKey: "inv-collect-" + suffix, Actor: actor}); err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"1141": 1000, "1150": -1000}, "paid and collected")

	// 3. Refunded in full, both teas back on the shelf: the books are back
	// where they were before the order, and no backdated sale is posted.
	refund(paid, "full", 2, true)
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"4090": -1000, "1141": -1000, "5100": -400, "1160": 400}, "full refund")
	if stock() != 40 {
		t.Errorf("stock after full refund: %d, want 40", stock())
	}
	if n := journals(fmt.Sprintf("pos-sale:%d", paid.ID)); n != 0 {
		t.Errorf("refund of an invoiced order posted %d backdated counter sale journals, want 0", n)
	}
	var reverses int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(reverses_journal_id, 0) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'pos-reversal:%' ORDER BY id DESC LIMIT 1`, f.ws.ID).Scan(&reverses); err != nil {
		t.Fatal(err)
	}
	var issue int64
	if err := pool.QueryRow(ctx, `SELECT id FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`, f.ws.ID, invoiceIssueSource(inv.ID)).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	if reverses != issue {
		t.Errorf("refund reverses journal %d, want the invoice's issue journal %d", reverses, issue)
	}

	// 4. Partial refund of one tea that cannot go back on the shelf: half the
	// sale and money come out, its cost becomes an inventory loss.
	second := place()
	inv2, err := invoices.Create(ctx, f.ws.ID, second.ID, today, today)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoices.AddPayment(ctx, f.ws.ID, inv2.ID, domain.InvoicePayment{PaidOn: today, Amount: 10, Method: domain.PayCard}, f.ws.CreatedBy); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Transition(ctx, f.ws.ID, second.ID, PickupAction{Action: "collect", Version: 3, EventKey: "inv-collect2-" + suffix, Actor: actor}); err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"4090": 1000, "1141": 1000, "5100": 400, "1160": -400}, "second order paid")
	refund(second, "damaged", 1, false)
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"4090": -500, "1141": -500, "5100": -200, "5190": 200}, "damaged partial refund")
	if stock() != 38 {
		t.Errorf("stock after damaged refund: %d, want 38", stock())
	}

	// 5. An unpaid invoice voided: its sale and its cost come back out; the
	// order still holds its stock.
	third := place()
	inv3, err := invoices.Create(ctx, f.ws.ID, third.ID, today, today)
	if err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"4090": 1000, "1150": 1000, "5100": 400, "1160": -400}, "third invoiced")
	if err := invoices.SetStatus(ctx, f.ws.ID, inv3.ID, domain.InvoiceStatusVoid, today); err != nil {
		t.Fatal(err)
	}
	books = f.wantDelta(t, f.ws.ID, books, map[string]int64{"4090": -1000, "1150": -1000, "5100": -400, "1160": 400}, "third voided")
	if journals(invoiceCostReversalSource(inv3.ID)) != 1 {
		t.Errorf("voided invoice %d: cost not reversed", inv3.ID)
	}
	if stock() != 36 {
		t.Errorf("stock after void: %d, want 36 (the order still holds two teas)", stock())
	}

	// 6. Every account against the documents: sales net of refunds, money
	// recorded net of refunds, open invoices, and cost of the goods still
	// sold on invoices that are not void.
	var orderNet, refundNet, payments, refunded, openInvoices, soldCost, lostCost int64
	q := func(dest *int64, sql string) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, f.ws.ID).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	q(&orderNet, `SELECT COALESCE(SUM(round((o.total - o.tax) * 100)), 0)::bigint FROM orders o
		JOIN invoices i ON i.order_id = o.id AND i.status <> 'void' WHERE o.workspace_id = $1`)
	q(&refundNet, `SELECT COALESCE(SUM(r.net_cents), 0)::bigint FROM sale_reversals r JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1`)
	q(&payments, `SELECT COALESCE(SUM(round(amount * 100)), 0)::bigint FROM invoice_payments WHERE workspace_id = $1`)
	q(&refunded, `SELECT COALESCE(SUM(t.amount_cents), 0)::bigint FROM sale_reversal_tenders t JOIN invoice_payments p ON p.id = t.payment_id WHERE p.workspace_id = $1`)
	q(&openInvoices, `SELECT COALESCE(SUM(round((amount - amount_paid) * 100)), 0)::bigint FROM invoices WHERE workspace_id = $1 AND status <> 'void'`)
	q(&soldCost, `SELECT COALESCE(SUM((i.unit_cost_snapshot * 100)::bigint * i.quantity * i.pack_units), 0)::bigint
		FROM order_items i JOIN invoices v ON v.order_id = i.order_id AND v.status <> 'void' WHERE v.workspace_id = $1`)
	q(&lostCost, `SELECT COALESCE(SUM(CASE WHEN ri.restocked THEN COALESCE(ri.cost_cents, 0) ELSE (i.unit_cost_snapshot * 100)::bigint * i.pack_units * ri.quantity END), 0)::bigint
		FROM sale_reversal_items ri JOIN order_items i ON i.id = ri.item_id JOIN sale_reversals r ON r.id = ri.reversal_id
		JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1`)
	if got := books["4090"]; got != orderNet-refundNet {
		t.Errorf("sales %d cents, documents %d", got, orderNet-refundNet)
	}
	if got := books["1141"]; got != payments-refunded {
		t.Errorf("card clearing %d cents, payments net of refunds %d", got, payments-refunded)
	}
	if got := books["1150"]; got != openInvoices {
		t.Errorf("receivables %d cents, open invoices %d", got, openInvoices)
	}
	// Cost of goods plus losses is the cost of goods invoiced less the cost
	// of what came back (restocked or written off moves out of COGS).
	if got := books["5100"] + books["5190"]; got != soldCost-lostCost+books["5190"] {
		t.Errorf("cost of goods %d + losses %d, documents: sold %d, returned or lost %d", books["5100"], books["5190"], soldCost, lostCost)
	}
	if got := books["5100"]; got != 200 {
		t.Errorf("cost of goods %d cents, want 200 (one tea of the second order still sold)", got)
	}
	if got := books["1160"]; got != -400 {
		t.Errorf("inventory moved %d cents, want -400 (one tea sold, one lost)", got)
	}
}
