package repository

// Books 20 (#590), counter-sale-and-refund slice, against a real database:
// a month of counter sales, refunds and a void for one business, then every
// journal balances, the trial balance agrees on both sides, and revenue, tax,
// cash, cost of goods and inventory reconcile to the sale and refund
// documents. A second business in the same database never shows up in the
// first one's books. Only what main posts today is asserted: other workflows
// (invoice payments, receipts, payroll, drawer variance) post no journal yet
// and are tracked on #590.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// novDay is a day of November 2026.
func novDay(d int) time.Time { return time.Date(2026, time.November, d, 0, 0, 0, 0, time.UTC) }

// checkBooksBalance holds after every event: no posted journal has unequal
// sides, every posted journal has a source key and lines, and the trial
// balance's two columns agree.
func (f posFixture) checkBooksBalance(t *testing.T, ws domain.Workspace, when string) accounting.TrialBalance {
	t.Helper()
	ctx := context.Background()
	if n := f.count(t, `SELECT COUNT(*) FROM (
		SELECT j.id FROM accounting_journals j
		LEFT JOIN accounting_lines l ON l.journal_id = j.id AND l.workspace_id = j.workspace_id
		WHERE j.workspace_id = $1 AND j.posted
		GROUP BY j.id HAVING COALESCE(SUM(l.debit_cents), 0) <> COALESCE(SUM(l.credit_cents), 0) OR COUNT(l.id) = 0
	) bad`, ws.ID); n != 0 {
		t.Fatalf("%s: %d posted journals are empty or do not balance", when, n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted AND COALESCE(source_key, '') = ''`, ws.ID); n != 0 {
		t.Fatalf("%s: %d posted journals have no source key", when, n)
	}
	tb, err := accounting.TrialBalanceAsOf(ctx, f.pool, int64(ws.ID), int64(ws.CreatedBy), novDay(30))
	if err != nil {
		t.Fatalf("%s: trial balance: %v", when, err)
	}
	if tb.TotalDebit != tb.TotalCredit {
		t.Fatalf("%s: trial balance debits %d, credits %d", when, tb.TotalDebit, tb.TotalCredit)
	}
	return tb
}

// sell makes one counter sale and returns it.
func (f posFixture) sell(t *testing.T, ws domain.Workspace, token string, day int, discount float64, items []domain.OrderItem, pays []domain.InvoicePayment) domain.Order {
	t.Helper()
	o := domain.Order{WorkspaceID: ws.ID, OrderDate: novDay(day), CreatedBy: domain.User{ID: ws.CreatedBy}, Status: domain.OrderStatusOpen,
		WalkIn: true, ClientToken: token, Items: items}
	if discount > 0 {
		o.OrderDiscount = domain.Discount{Amount: discount}
	}
	sale, err := f.orders.CreateSale(context.Background(), o, pays, ws.CreatedBy, novDay(day))
	if err != nil {
		t.Fatalf("sale %s: %v", token, err)
	}
	return sale
}

// reverse quotes and then confirms one refund (or void when kind is
// SaleVoid and items is nil) and returns the recorded reversal and the
// confirmed request, so a test can replay it.
func (f posFixture) reverse(t *testing.T, ws domain.Workspace, orderID int, token, kind string, day int, items map[int]domain.ReturnItem) (domain.SaleReversal, domain.SaleReversal) {
	t.Helper()
	ctx := context.Background()
	actor := domain.User{ID: ws.CreatedBy}
	r := domain.SaleReversal{Token: token, Kind: kind, Date: novDay(day), Reason: "Month test", Quote: true, Items: items}
	q, err := f.orders.ReverseSale(ctx, ws.ID, orderID, actor, r)
	if err != nil {
		t.Fatalf("quote %s: %v", token, err)
	}
	r.Quote, r.Confirmation = false, q.Confirmation
	done, err := f.orders.ReverseSale(ctx, ws.ID, orderID, actor, r)
	if err != nil {
		t.Fatalf("reverse %s: %v", token, err)
	}
	return done, r
}

// docTotals reads, from the sale and refund documents alone (never from the
// journals), what the books of one business must show.
type docTotals struct {
	netCents, taxCents                  int64
	soldCost, restoredCost, damagedCost int64
	cashCents, noncashCents             int64
}

func (f posFixture) docTotals(t *testing.T, ws int) docTotals {
	t.Helper()
	ctx := context.Background()
	var d docTotals
	q := func(sql string, dest ...any) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, sql, ws).Scan(dest...); err != nil {
			t.Fatal(err)
		}
	}
	var soldNet, soldTax, refNet, refTax int64
	q(`SELECT COALESCE(SUM((total - tax) * 100), 0)::bigint, COALESCE(SUM(tax * 100), 0)::bigint FROM orders WHERE workspace_id = $1`, &soldNet, &soldTax)
	q(`SELECT COALESCE(SUM(r.net_cents), 0)::bigint, COALESCE(SUM(r.tax_cents), 0)::bigint
		FROM sale_reversals r JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1`, &refNet, &refTax)
	d.netCents, d.taxCents = soldNet-refNet, soldTax-refTax
	q(`SELECT COALESCE(SUM((i.unit_cost_snapshot * 100)::bigint * i.quantity * i.pack_units), 0)::bigint
		FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1`, &d.soldCost)
	q(`SELECT COALESCE(SUM(CASE WHEN ri.restocked THEN COALESCE(ri.cost_cents, 0) ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN ri.restocked THEN 0 ELSE (i.unit_cost_snapshot * 100)::bigint * i.pack_units * ri.quantity END), 0)::bigint
		FROM sale_reversal_items ri
		JOIN sale_reversals r ON r.id = ri.reversal_id
		JOIN order_items i ON i.id = ri.item_id
		JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1`, &d.restoredCost, &d.damagedCost)
	var cashIn, noncashIn, cashOut, noncashOut int64
	q(`SELECT COALESCE(SUM(CASE WHEN method = 'cash' THEN (amount * 100)::bigint END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN method <> 'cash' THEN (amount * 100)::bigint END), 0)::bigint
		FROM invoice_payments WHERE workspace_id = $1`, &cashIn, &noncashIn)
	q(`SELECT COALESCE(SUM(CASE WHEN t.method = 'cash' THEN t.amount_cents END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN t.method <> 'cash' THEN t.amount_cents END), 0)::bigint
		FROM sale_reversal_tenders t JOIN invoice_payments p ON p.id = t.payment_id WHERE p.workspace_id = $1`, &cashOut, &noncashOut)
	d.cashCents, d.noncashCents = cashIn-cashOut, noncashIn-noncashOut
	return d
}

func TestBooksMonthCounterSalesAndRefundsReconcile(t *testing.T) {
	f := newPOSFixture(t, "month")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 5); err != nil {
		t.Fatal(err)
	}
	if err := setTestRate(ctx, f.orders, f.other.ID, 8); err != nil {
		t.Fatal(err)
	}
	soap := f.product(t, f.ws, "SOAP", 9, 3.75)
	mug := f.product(t, f.ws, "MUG", 10, 6)
	tea := f.product(t, f.ws, "TEA", 4, 1.5)
	vase := f.product(t, f.other, "VASE", 25, 10)
	item := func(p domain.Product, qty int) domain.OrderItem {
		return domain.OrderItem{ProductID: p.ID, Quantity: qty}
	}
	cash := func(d float64) domain.InvoicePayment { return domain.InvoicePayment{Amount: d, Method: domain.PayCash} }
	card := func(d float64) domain.InvoicePayment { return domain.InvoicePayment{Amount: d, Method: domain.PayCard} }
	zelle := func(d float64) domain.InvoicePayment {
		return domain.InvoicePayment{Amount: d, Method: domain.PayZelle}
	}

	f.checkBooksBalance(t, f.ws, "empty books")

	// Shop A's month. Net/tax at 5%: s1 18.00/0.90, s2 30.00/1.50, s3 20.00/1.00,
	// s4 (2 mugs, $2 off) 18.00/0.90, s5 17.00/0.85, s6 26.00/1.30, s7 18.00/0.90.
	s1 := f.sell(t, f.ws, "m-s1", 2, 0, []domain.OrderItem{item(soap, 2)}, []domain.InvoicePayment{cash(18.90)})
	f.checkBooksBalance(t, f.ws, "after s1")
	s2 := f.sell(t, f.ws, "m-s2", 4, 0, []domain.OrderItem{item(mug, 3)}, []domain.InvoicePayment{cash(20), card(11.50)})
	s3 := f.sell(t, f.ws, "m-s3", 6, 0, []domain.OrderItem{item(tea, 5)}, []domain.InvoicePayment{zelle(21)})
	s4 := f.sell(t, f.ws, "m-s4", 9, 2, []domain.OrderItem{item(mug, 2)}, []domain.InvoicePayment{cash(18.90)})
	s5 := f.sell(t, f.ws, "m-s5", 12, 0, []domain.OrderItem{item(soap, 1), item(tea, 2)}, []domain.InvoicePayment{card(17.85)})
	s6 := f.sell(t, f.ws, "m-s6", 15, 0, []domain.OrderItem{item(tea, 4), item(mug, 1)}, []domain.InvoicePayment{cash(27.30)})
	s7 := f.sell(t, f.ws, "m-s7", 20, 0, []domain.OrderItem{item(soap, 2)}, []domain.InvoicePayment{cash(18.90)})
	f.checkBooksBalance(t, f.ws, "after all sales")
	for _, s := range []domain.Order{s1, s2, s3, s4, s5, s6, s7} {
		if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted AND source_key = $2`,
			f.ws.ID, fmt.Sprintf("pos-sale:%d", s.ID)); n != 1 {
			t.Errorf("order %d has %d sale journals, want 1", s.ID, n)
		}
	}

	// Shop B trades in the same database during the same month.
	b1 := f.sell(t, f.other, "b-s1", 3, 0, []domain.OrderItem{item(vase, 2)}, []domain.InvoicePayment{cash(54)})
	f.sell(t, f.other, "b-s2", 10, 0, []domain.OrderItem{item(vase, 1)}, []domain.InvoicePayment{card(27)})
	f.checkBooksBalance(t, f.other, "shop B after sales")

	// Refunds: s2 in full, one soap of s1, one mug of s4 damaged, s7 voided
	// the day it was made.
	itemOf := func(o domain.Order) int {
		t.Helper()
		got, err := f.orders.Get(ctx, f.ws.ID, o.ID)
		if err != nil || len(got.Items) == 0 {
			t.Fatalf("read order %d: %v", o.ID, err)
		}
		return got.Items[0].ID
	}
	r2, _ := f.reverse(t, f.ws, s2.ID, "m-r2", domain.SaleRefund, 18, map[int]domain.ReturnItem{itemOf(s2): {Quantity: 3, Restock: true}})
	f.checkBooksBalance(t, f.ws, "after full refund of s2")
	r1, r1req := f.reverse(t, f.ws, s1.ID, "m-r1", domain.SaleRefund, 22, map[int]domain.ReturnItem{itemOf(s1): {Quantity: 1, Restock: true}})
	f.reverse(t, f.ws, s4.ID, "m-r4", domain.SaleRefund, 24, map[int]domain.ReturnItem{itemOf(s4): {Quantity: 1, Restock: false}})
	f.reverse(t, f.ws, s7.ID, "m-r7", domain.SaleVoid, 20, nil)
	f.checkBooksBalance(t, f.ws, "after all refunds")
	f.reverse(t, f.other, b1.ID, "b-r1", domain.SaleRefund, 11, func() map[int]domain.ReturnItem {
		got, err := f.orders.Get(ctx, f.other.ID, b1.ID)
		if err != nil {
			t.Fatal(err)
		}
		return map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 2, Restock: true}}
	}())
	f.checkBooksBalance(t, f.other, "shop B after refund")
	if r2.ID == 0 || r1.ID == 0 {
		t.Fatalf("reversal ids %d, %d", r2.ID, r1.ID)
	}

	// Negative cases: a second refund beyond what was sold is refused, and a
	// replay of a confirmed refund posts nothing new.
	journalsBefore := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID)
	over := domain.SaleReversal{Token: "m-over", Kind: domain.SaleRefund, Date: novDay(25), Reason: "Too many", Quote: true,
		Items: map[int]domain.ReturnItem{itemOf(s1): {Quantity: 2, Restock: true}}}
	if _, err := f.orders.ReverseSale(ctx, f.ws.ID, s1.ID, f.actor, over); !errors.Is(err, ErrInvalidReversal) {
		t.Errorf("refund beyond the quantity sold: %v", err)
	}
	if again, err := f.orders.ReverseSale(ctx, f.ws.ID, s1.ID, f.actor, r1req); err != nil || again.ID != r1.ID {
		t.Errorf("replay of a confirmed refund: id %d, %v", again.ID, err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID); n != journalsBefore {
		t.Errorf("refusal and replay changed the journal count from %d to %d", journalsBefore, n)
	}
	// Shop B's owner cannot refund shop A's sale.
	if _, err := f.orders.ReverseSale(ctx, f.other.ID, s3.ID, domain.User{ID: f.other.CreatedBy}, over); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-business refund: %v", err)
	}

	// 7 sales and 4 reversals, each posted once.
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted`, f.ws.ID); n != 11 {
		t.Errorf("shop A has %d posted journals, want 11", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted`, f.other.ID); n != 3 {
		t.Errorf("shop B has %d posted journals, want 3", n)
	}

	// Reconcile shop A's books to its documents. Figures worked by hand:
	// sold net 147.00, tax 7.35; refunded net 66.00, tax 3.30; so revenue
	// 81.00 and tax payable 4.05. Cost sold 71.25; 29.25 went back on the
	// shelf and 6.00 was damaged, so cost of goods 36.00, write-down 6.00 and
	// inventory down 42.00. Cash 46.20, noncash 38.85.
	tb := f.checkBooksBalance(t, f.ws, "month end")
	doc := f.docTotals(t, f.ws.ID)
	if doc.netCents != 8100 || doc.taxCents != 405 || doc.soldCost != 7125 || doc.restoredCost != 2925 || doc.damagedCost != 600 ||
		doc.cashCents != 4620 || doc.noncashCents != 3885 {
		t.Fatalf("documents say %+v", doc)
	}
	got := f.accountTotals(t, f.ws.ID) // debit minus credit
	want := map[string]int64{
		"4090": -doc.netCents,
		"2130": -doc.taxCents,
		"1100": doc.cashCents,
		"1141": doc.noncashCents,
		"5100": doc.soldCost - doc.restoredCost - doc.damagedCost,
		"5190": doc.damagedCost,
		"1160": -(doc.soldCost - doc.restoredCost),
	}
	for code, v := range want {
		if got[code] != v {
			t.Errorf("shop A account %s: %d, want %d", code, got[code], v)
		}
	}
	if got["1150"] != 0 {
		t.Errorf("receivable %d, want 0: every counter sale was paid in full", got["1150"])
	}
	if len(got) != len(want) {
		t.Errorf("shop A has postings on %v, want only %d accounts", got, len(want))
	}
	if doc.cashCents+doc.noncashCents != doc.netCents+doc.taxCents {
		t.Errorf("money kept %d != revenue plus tax %d", doc.cashCents+doc.noncashCents, doc.netCents+doc.taxCents)
	}
	var tbDebit int64
	for _, r := range tb.Rows {
		tbDebit += r.Debit - r.Credit
		if w, ok := want[r.Code]; !ok || r.Debit-r.Credit != w {
			t.Errorf("trial balance row %s: %d, want %d", r.Code, r.Debit-r.Credit, w)
		}
	}
	if tbDebit != 0 {
		t.Errorf("trial balance rows sum to %d, want 0", tbDebit)
	}
	// Stock on hand follows the documents: 100 less sold plus restocked units.
	for _, c := range []struct {
		p    domain.Product
		want int
	}{{soap, 98}, {mug, 97}, {tea, 89}} {
		if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, c.p.ID); n != c.want {
			t.Errorf("stock of %s: %d, want %d", c.p.SKU, n, c.want)
		}
	}
	// The trial balance as of mid-month holds only what had happened by then.
	mid, err := accounting.TrialBalanceAsOf(ctx, f.pool, int64(f.ws.ID), int64(f.actor.ID), novDay(10))
	if err != nil || mid.TotalDebit != mid.TotalCredit || mid.TotalDebit == 0 {
		t.Errorf("mid-month trial balance %+v: %v", mid, err)
	}

	// Shop B: its own figures, and none of it in shop A.
	bDoc := f.docTotals(t, f.other.ID)
	if bDoc.netCents != 2500 || bDoc.taxCents != 200 || bDoc.soldCost != 3000 || bDoc.restoredCost != 2000 {
		t.Fatalf("shop B documents say %+v", bDoc)
	}
	bGot := f.accountTotals(t, f.other.ID)
	bWant := map[string]int64{"4090": -2500, "2130": -200, "1100": 0, "1141": 2700, "5100": 1000, "1160": -1000}
	for code, v := range bWant {
		if bGot[code] != v {
			t.Errorf("shop B account %s: %d, want %d", code, bGot[code], v)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_lines l JOIN accounting_accounts a ON a.id = l.account_id
		WHERE l.workspace_id = $1 AND a.workspace_id <> l.workspace_id`, f.ws.ID); n != 0 {
		t.Errorf("%d lines of shop A sit on another business's accounts", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals j JOIN orders o ON j.source_key = 'pos-sale:' || o.id
		WHERE j.workspace_id = $1 AND o.workspace_id <> j.workspace_id`, f.ws.ID); n != 0 {
		t.Errorf("%d journals of shop A belong to another business's orders", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals j JOIN sale_reversals r ON j.source_key = 'pos-reversal:' || r.id
		JOIN orders o ON o.id = r.order_id WHERE j.workspace_id = $1 AND o.workspace_id <> j.workspace_id`, f.ws.ID); n != 0 {
		t.Errorf("%d reversal journals of shop A belong to another business's orders", n)
	}
	// A shop's owner cannot read the other shop's trial balance.
	if _, err := accounting.TrialBalanceAsOf(ctx, f.pool, int64(f.ws.ID), int64(f.other.CreatedBy), novDay(30)); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("another business's owner read shop A's trial balance: %v", err)
	}
}
