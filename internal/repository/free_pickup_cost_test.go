package repository

// A free online pickup records what the goods cost (#1663), against a real
// database. The issue's example: 10 bought at $4.00, 3 given away on a
// $0.00 online pickup. The handover issues a $0.00 invoice, settled at
// once like a free counter sale, so the cost moves from inventory (1160)
// to cost of goods (5100) once, and a refund puts it back once.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type freePickups struct {
	poFixture
	flow   *PickupWorkflowRepository
	slug   string
	suffix string
	item   domain.Product
	placed int
}

// newFreePickups buys 10 of an item at $4.00 on a purchase order, so the
// books hold $40.00 of inventory, and puts it online for pickup at $0.00.
func newFreePickups(t *testing.T, tag string) *freePickups {
	t.Helper()
	f := newPOFixture(t, tag)
	ctx := context.Background()
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, f.actor.ID, 0); err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	slug := "free-" + suffix
	if err := SaveStorefront(ctx, f.pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Free", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Orders, handovers and refunds are dated the business's today.
	day, err := businessDay(ctx, f.pool, f.ws.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.day = day
	item := f.poProduct(t, "GIFT-"+suffix, 0, 0, 0)
	po := f.order(t, item, 10, 400)
	if _, err := f.receive(po, 10, poKey("free-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 4000, InvoiceRef: "BILL-" + suffix, On: day, Key: poKey("free-bill")}, f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 0 WHERE id = $1`, item.ID); err != nil {
		t.Fatal(err)
	}
	fp := &freePickups{poFixture: f, flow: NewPickupWorkflowRepository(f.repos), slug: slug, suffix: suffix, item: item}
	fp.books(t, 4000, 0, "10 bought at $4.00")
	return fp
}

// ready places a $0.00 pickup for qty of the item and takes it to ready.
func (f *freePickups) ready(t *testing.T, qty int) int {
	t.Helper()
	ctx := context.Background()
	f.placed++
	o, err := CreateGuestPickup(ctx, f.pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: f.slug, Name: "Ana Lee",
		Email: "ana-" + f.suffix + "@example.test", Phone: "555-0100", Token: fmt.Sprintf("free-pickup-token-%s-%03d", f.suffix, f.placed),
		ExpectedCents: 0, UnitPrices: []int64{0}, Items: []domain.OrderItem{{ProductID: f.item.ID, Quantity: qty}}})
	if err != nil {
		t.Fatal(err)
	}
	for v, action := range []string{"accept", "prepare", "ready"} {
		if _, err := f.flow.Transition(ctx, f.ws.ID, o.ID, PickupAction{Action: action, Version: v, EventKey: f.key(o.ID, action),
			Actor: f.actor, EstimateMinutes: 10}); err != nil {
			t.Fatalf("order %d %s: %v", o.ID, action, err)
		}
	}
	return o.ID
}

func (f *freePickups) key(order int, label string) string {
	return fmt.Sprintf("free-%s-%d-%s", f.suffix, order, label)
}

// handOver is the collect step as the pickup queue sends it for an order
// with nothing to pay.
func (f *freePickups) handOver(order int, label string) PickupAction {
	return PickupAction{Action: "collect", Version: 3, EventKey: f.key(order, label), Actor: f.actor,
		BusinessDay: f.day, InvoiceDueDays: InvoiceTermsDays}
}

// books checks inventory and cost of goods, that nothing else but the
// purchase moved, and that every journal balances.
func (f *freePickups) books(t *testing.T, inventory, cost int64, when string) {
	t.Helper()
	if got := f.codeBalance(t, f.ws.ID, "1160"); got != inventory {
		t.Errorf("%s: inventory (1160) %d cents, want %d", when, got, inventory)
	}
	if got := f.codeBalance(t, f.ws.ID, "5100"); got != cost {
		t.Errorf("%s: cost of goods (5100) %d cents, want %d", when, got, cost)
	}
	for _, code := range []string{"4090", "1150"} {
		if got := f.codeBalance(t, f.ws.ID, code); got != 0 {
			t.Errorf("%s: account %s %d cents, want 0: nothing was charged", when, code, got)
		}
	}
	f.booksBalanceAsOf(t, f.ws, time.Now().UTC().AddDate(0, 0, 1), when)
}

func (f *freePickups) stock(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, f.item.ID)
}

// checksClean fails if the pickup check or the inventory check lists
// anything for the business.
func (f *freePickups) checksClean(t *testing.T, when string) {
	t.Helper()
	ctx := context.Background()
	found, _, err := f.flow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Errorf("%s: pickup check lists %+v, want nothing", when, found)
	}
	inv, err := InventoryDiscrepancies(ctx, f.pool, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv) != 0 {
		t.Errorf("%s: inventory check lists %+v, want nothing", when, inv)
	}
}

// The issue's steps and figures: 3 of 10 given away on a $0.00 pickup.
// Before the fix the handover left inventory at $40.00 and cost of goods
// at $0.00.
func TestFreePickupPostsItsCost(t *testing.T) {
	f := newFreePickups(t, "free-pickup")
	ctx := context.Background()
	otherJournals := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.other.ID)

	id := f.ready(t, 3)
	if s := f.stock(t); s != 7 {
		t.Fatalf("stock after the order %d, want 7", s)
	}
	f.books(t, 4000, 0, "order placed, not handed over")

	// Another business can't hand it over, and issues nothing.
	if _, err := f.flow.Transition(ctx, f.other.ID, id, f.handOver(id, "outsider")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another business's handover: %v, want ErrNotFound", err)
	}

	collect := f.handOver(id, "collect")
	r, err := f.flow.Transition(ctx, f.ws.ID, id, collect)
	if err != nil {
		t.Fatal(err)
	}
	if r.Stage != "collected" {
		t.Fatalf("stage %q, want collected", r.Stage)
	}
	f.books(t, 2800, 1200, "free pickup handed over")
	if s := f.stock(t); s != 7 {
		t.Errorf("the handover moved stock: %d, want 7", s)
	}

	var invoiceID int
	var status string
	var amount int64
	var issued time.Time
	var paidOn *time.Time
	if err := f.pool.QueryRow(ctx, `SELECT id, status, round(amount * 100)::bigint, issue_date, paid_on FROM invoices WHERE workspace_id = $1 AND order_id = $2`,
		f.ws.ID, id).Scan(&invoiceID, &status, &amount, &issued, &paidOn); err != nil {
		t.Fatalf("the handover issued no invoice: %v", err)
	}
	if status != domain.InvoiceStatusPaid || amount != 0 || !issued.Equal(f.day) || paidOn == nil || !paidOn.Equal(f.day) {
		t.Errorf("invoice: %s, %d cents, issued %v, paid %v; want paid, 0, on %v", status, amount, issued, paidOn, f.day)
	}
	if d := f.journalDate(t, f.ws.ID, invoiceCostSource(invoiceID)); !d.Equal(f.day) {
		t.Errorf("cost dated %v, want the handover's day %v", d, f.day)
	}
	if n := f.journalsFor(t, f.ws.ID, "invoice-issue:"); n != 0 {
		t.Errorf("a $0.00 handover posted %d revenue journals, want 0", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM pickup_workflows WHERE order_id = $1 AND unpaid_handoff_cents IS NOT NULL`, id); n != 0 {
		t.Errorf("a free handover was recorded as unpaid")
	}
	f.checksClean(t, "free pickup handed over")

	// The same submit again, and another from the stale page: nothing more.
	if r, err := f.flow.Transition(ctx, f.ws.ID, id, collect); err != nil || !r.Replayed {
		t.Errorf("repeat submit: %+v, %v", r, err)
	}
	if _, err := f.flow.Transition(ctx, f.ws.ID, id, f.handOver(id, "collect-again")); !errors.Is(err, ErrStatusChange) {
		t.Errorf("second handover: %v, want ErrStatusChange", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE order_id = $1`, id); n != 1 {
		t.Errorf("%d invoices, want 1", n)
	}
	f.books(t, 2800, 1200, "repeat submits")

	// Handed over, it can't be cancelled: only refunded.
	if err := f.orders.SetStatus(ctx, f.ws.ID, id, domain.OrderStatusCancelled); !errors.Is(err, ErrPickupDeclineRequired) {
		t.Errorf("cancel after the handover: %v, want ErrPickupDeclineRequired", err)
	}
	decline := PickupAction{Action: "decline", Version: 4, EventKey: f.key(id, "decline"), Actor: f.actor, Reason: "Changed mind"}
	if _, err := f.flow.Transition(ctx, f.ws.ID, id, decline); !errors.Is(err, ErrStatusChange) {
		t.Errorf("decline after the handover: %v, want ErrStatusChange", err)
	}
	f.books(t, 2800, 1200, "refused cancel")

	// One back damaged, then two back on the shelf, each sent twice, as a
	// free counter sale's refund does (#1661): the damaged unit's cost moves
	// to the damaged-goods account, the two restocked go back to inventory.
	f.refund(t, id, "free-damaged", 1, false)
	f.books(t, 2800, 800, "one back damaged")
	f.refund(t, id, "free-restocked", 2, true)
	f.books(t, 3600, 0, "two back on the shelf")
	if got := f.codeBalance(t, f.ws.ID, "5190"); got != 400 {
		t.Errorf("damaged goods (5190) %d cents, want 400", got)
	}
	if s := f.stock(t); s != 9 {
		t.Errorf("stock after the refund %d, want 9", s)
	}

	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.other.ID); n != otherJournals {
		t.Errorf("another business's books changed: %d journals, was %d", n, otherJournals)
	}
}

// refund returns quantity units of a handed-over order's only line, the
// confirmed form sent twice.
func (f *freePickups) refund(t *testing.T, order int, token string, quantity int, restock bool) {
	t.Helper()
	ctx := context.Background()
	got, err := f.orders.Get(ctx, f.ws.ID, order)
	if err != nil {
		t.Fatal(err)
	}
	r := domain.SaleReversal{Token: token + "-" + f.suffix, Kind: domain.SaleRefund, Date: f.day, Reason: "Brought back", Quote: true,
		Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: quantity, Restock: restock}}}
	q, err := f.orders.ReverseSale(ctx, f.ws.ID, order, f.actor, r)
	if err != nil {
		t.Fatalf("quote %s: %v", token, err)
	}
	r.Quote, r.Confirmation = false, q.Confirmation
	for range 2 {
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, order, f.actor, r); err != nil {
			t.Fatalf("refund %s: %v", token, err)
		}
	}
}

// A free pickup handed over before this fix has no invoice. The pickup
// check now lists it, and creating its $0.00 invoice by hand records the
// cost (#1661) and clears the finding.
func TestFreePickupWithoutInvoiceIsListed(t *testing.T) {
	f := newFreePickups(t, "free-pickup-old")
	ctx := context.Background()
	id := f.ready(t, 3)
	// What a handover did before the fix: fulfilled, collected, no invoice.
	if _, err := f.pool.Exec(ctx, `UPDATE pickup_workflows SET stage = 'collected', collected_at = NOW() WHERE order_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE orders SET status = 'fulfilled' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.books(t, 4000, 0, "handed over before the fix")
	found, _, err := f.flow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].OrderID != id || found[0].Kind != DiscrepancyFreeNotInvoiced {
		t.Fatalf("pickup check: %+v, want order %d given away with no invoice", found, id)
	}
	if other, _, err := f.flow.PickupDiscrepancies(ctx, f.other.ID, time.Now(), 0); err != nil || len(other) != 0 {
		t.Errorf("another business's pickup check: %+v, %v; want nothing", other, err)
	}
	if _, err := NewInvoiceRepository(f.repos).Create(ctx, f.ws.ID, id, f.day, f.day); err != nil {
		t.Fatal(err)
	}
	f.books(t, 2800, 1200, "invoiced by hand")
	f.checksClean(t, "invoiced by hand")
}

// A $0.00 invoice voided before the handover took its cost back out, and an
// order can't have a second invoice, so the handover issues none. The pickup
// check lists the order as voided instead of passing it silently (#1772
// review). Nothing is posted twice.
func TestFreePickupWithVoidedInvoiceIsListed(t *testing.T) {
	f := newFreePickups(t, "free-pickup-void")
	ctx := context.Background()
	invoices := NewInvoiceRepository(f.repos)
	id := f.ready(t, 3)
	inv, err := invoices.Create(ctx, f.ws.ID, id, f.day, f.day)
	if err != nil {
		t.Fatal(err)
	}
	f.books(t, 2800, 1200, "invoiced by hand")
	if err := invoices.SetStatus(ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, f.day); err != nil {
		t.Fatal(err)
	}
	f.books(t, 4000, 0, "invoice voided")

	collect := f.handOver(id, "collect")
	if r, err := f.flow.Transition(ctx, f.ws.ID, id, collect); err != nil || r.Stage != "collected" {
		t.Fatalf("handover: %+v, %v", r, err)
	}
	if r, err := f.flow.Transition(ctx, f.ws.ID, id, collect); err != nil || !r.Replayed {
		t.Errorf("repeat submit: %+v, %v", r, err)
	}
	f.books(t, 4000, 0, "handed over after the void")
	if s := f.stock(t); s != 7 {
		t.Errorf("stock %d, want 7", s)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, id); n != 1 {
		t.Errorf("%d invoices, want only the voided one", n)
	}
	found, _, err := f.flow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].OrderID != id || found[0].Kind != DiscrepancyFreeNotInvoiced || found[0].Detail != "void" {
		t.Fatalf("pickup check: %+v, want order %d given away with its invoice voided", found, id)
	}
	if other, _, err := f.flow.PickupDiscrepancies(ctx, f.other.ID, time.Now(), 0); err != nil || len(other) != 0 {
		t.Errorf("another business's pickup check: %+v, %v; want nothing", other, err)
	}

	// An invoice voided after the handover was taken out on purpose: a
	// second free pickup invoiced by the handover and then voided is not
	// listed.
	later := f.ready(t, 2)
	if _, err := f.flow.Transition(ctx, f.ws.ID, later, f.handOver(later, "collect")); err != nil {
		t.Fatal(err)
	}
	var laterInvoice int
	if err := f.pool.QueryRow(ctx, `SELECT id FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, later).Scan(&laterInvoice); err != nil {
		t.Fatal(err)
	}
	// The invoice page can't void a paid invoice, so mark it void directly,
	// after the handover, as one taken out on purpose would be.
	if _, err := f.pool.Exec(ctx, `UPDATE invoices SET status = 'void', paid_on = NULL, updated_at = NOW() + interval '1 second' WHERE id = $1`, laterInvoice); err != nil {
		t.Fatal(err)
	}
	found, _, err = f.flow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].OrderID != id {
		t.Errorf("pickup check: %+v, want only order %d", found, id)
	}
}

// A $0.00 invoice created by hand before the handover already posted the
// cost. The handover posts nothing more and settles it, so it never counts
// as an overdue invoice.
func TestFreePickupHandMadeInvoiceIsSettled(t *testing.T) {
	f := newFreePickups(t, "free-pickup-hand")
	ctx := context.Background()
	id := f.ready(t, 3)
	inv, err := NewInvoiceRepository(f.repos).Create(ctx, f.ws.ID, id, f.day, f.day)
	if err != nil {
		t.Fatal(err)
	}
	f.books(t, 2800, 1200, "invoiced by hand")
	collect := f.handOver(id, "collect")
	if r, err := f.flow.Transition(ctx, f.ws.ID, id, collect); err != nil || r.Stage != "collected" {
		t.Fatalf("handover: %+v, %v", r, err)
	}
	if r, err := f.flow.Transition(ctx, f.ws.ID, id, collect); err != nil || !r.Replayed {
		t.Errorf("repeat submit: %+v, %v", r, err)
	}
	f.books(t, 2800, 1200, "handed over")
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`, f.ws.ID, invoiceCostSource(inv.ID)); n != 1 {
		t.Errorf("%d cost journals for the invoice, want 1", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, id); n != 1 {
		t.Errorf("%d invoices, want 1", n)
	}
	var status string
	var paidOn *time.Time
	if err := f.pool.QueryRow(ctx, `SELECT status, paid_on FROM invoices WHERE id = $1`, inv.ID).Scan(&status, &paidOn); err != nil {
		t.Fatal(err)
	}
	if status != domain.InvoiceStatusPaid || paidOn == nil || !paidOn.Equal(f.day) {
		t.Errorf("hand-made invoice %s, paid %v; want paid on %v", status, paidOn, f.day)
	}
	f.checksClean(t, "handed over")
}

// A dish made to order (#1158) keeps no stock and its cost is the owner's
// estimate, which never enters the books. A free dish pickup handed over
// with no invoice therefore has no goods' cost left in stock, so the
// pickup check doesn't list it; and the handover's $0.00 invoice posts no
// cost for it.
func TestFreeDishPickupIsNotListed(t *testing.T) {
	f := newFreePickups(t, "free-dish")
	ctx := context.Background()
	dish, err := NewProductRepository(f.repos).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "DISH-" + f.suffix, Name: "Fried chicken",
		Unit: "each", Price: 9, Cost: 3, Status: domain.ProductStatusActive, MadeToOrder: true}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 0 WHERE id = $1`, dish.ID); err != nil {
		t.Fatal(err)
	}
	f.item = dish

	// Handed over before #1772: fulfilled, collected, no invoice.
	old := f.ready(t, 2)
	if n := f.count(t, `SELECT COUNT(*) FROM order_items WHERE order_id = $1 AND unit_cost_snapshot > 0 AND NOT stock_tracked`, old); n != 1 {
		t.Fatalf("the dish line has no estimate on it (%d lines), so this test proves nothing", n)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE pickup_workflows SET stage = 'collected', collected_at = NOW() WHERE order_id = $1`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE orders SET status = 'fulfilled' WHERE id = $1`, old); err != nil {
		t.Fatal(err)
	}
	f.checksClean(t, "free dish handed over with no invoice")

	// Handed over now: the $0.00 invoice moves no cost.
	id := f.ready(t, 2)
	if _, err := f.flow.Transition(ctx, f.ws.ID, id, f.handOver(id, "collect")); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, id); n != 1 {
		t.Errorf("%d invoices for the free dish pickup, want 1", n)
	}
	f.books(t, 4000, 0, "free dish handed over")
	f.checksClean(t, "free dish handed over")
}

// A dish that lists a tracked ingredient (#1529) takes it from stock, and
// the books take what it cost. A free pickup of it handed over with no
// invoice leaves that cost in stock, so the pickup check lists it, and
// invoicing it by hand posts the ingredient's cost.
func TestFreeIngredientDishPickupIsListed(t *testing.T) {
	f := newFreePickups(t, "free-recipe")
	ctx := context.Background()
	dish, err := NewProductRepository(f.repos).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "MEAL-" + f.suffix, Name: "Meal",
		Unit: "each", Price: 9, Cost: 3, Status: domain.ProductStatusActive, MadeToOrder: true}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewDishIngredientRepository(f.repos).Set(ctx, f.ws.ID, dish.ID, f.item.ID, 1, f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 0 WHERE id = $1`, dish.ID); err != nil {
		t.Fatal(err)
	}
	gift := f.item
	f.item = dish
	id := f.ready(t, 3)
	f.item = gift
	if s := f.stock(t); s != 7 {
		t.Fatalf("ingredient stock after the order %d, want 7", s)
	}
	// Handed over before #1772: fulfilled, collected, no invoice.
	if _, err := f.pool.Exec(ctx, `UPDATE pickup_workflows SET stage = 'collected', collected_at = NOW() WHERE order_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE orders SET status = 'fulfilled' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.books(t, 4000, 0, "free meal handed over before the fix")
	found, _, err := f.flow.PickupDiscrepancies(ctx, f.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].OrderID != id || found[0].Kind != DiscrepancyFreeNotInvoiced {
		t.Fatalf("pickup check: %+v, want order %d given away with no invoice", found, id)
	}
	if _, err := NewInvoiceRepository(f.repos).Create(ctx, f.ws.ID, id, f.day, f.day); err != nil {
		t.Fatal(err)
	}
	f.books(t, 2800, 1200, "invoiced by hand")
	f.checksClean(t, "invoiced by hand")
}
