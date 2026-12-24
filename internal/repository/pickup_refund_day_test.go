package repository

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// A pickup paid on Monday and cancelled on Tuesday (#1371): Tuesday's drawer
// expects the cash to be gone, closing it books no shortage, and Monday keeps
// what it collected. Skipped without TEST_DATABASE_URL.
func TestPickupRefundOnALaterDay(t *testing.T) {
	d := newDrawerDays(t, "pickup-refund")
	f, ctx := d.f, context.Background()
	mon, tue := f.day, f.day.AddDate(0, 0, 1)
	wed, thu := f.day.AddDate(0, 0, 2), f.day.AddDate(0, 0, 3)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	slug := "refund-" + suffix
	_, err := f.pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, f.ws.ID)
	check(err)
	check(SaveStorefront(ctx, f.pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Refund", PickupAddress: "1 Main St", Enabled: true}))
	var tea int
	check(f.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 10, 4, 40, 'active', true, true, 10) RETURNING id`, f.ws.ID).Scan(&tea))

	invoices, pickups := NewInvoiceRepository(f.repos), NewPickupWorkflowRepository(f.repos)
	placed := 0
	// invoiced places a $20.00 pickup and invoices it on day. The same email
	// each time, so every order is on one customer's account.
	invoiced := func(day time.Time) (int, int) {
		t.Helper()
		placed++
		o, err := CreateGuestPickup(ctx, f.pool, GuestPickup{
			WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("refund-guest-pickup-token-%s-%03d", suffix, placed), ExpectedCents: 2000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}},
		})
		check(err)
		inv, err := invoices.Create(ctx, f.ws.ID, o.ID, day, day.AddDate(0, 0, 7))
		check(err)
		return o.ID, inv.ID
	}
	// paid is an invoiced pickup paid in full on day.
	paid := func(day time.Time, method string) int {
		t.Helper()
		order, inv := invoiced(day)
		_, err := invoices.AddPayment(ctx, f.ws.ID, inv, domain.InvoicePayment{PaidOn: day, Amount: 20, Method: method}, f.actor.ID)
		check(err)
		return order
	}
	decline := func(order int, day time.Time) PickupResult {
		t.Helper()
		res, err := pickups.Transition(ctx, f.ws.ID, order, PickupAction{
			Action: "decline", ReversePayments: true, Version: 0, Reason: "Out of stock", BusinessDay: day,
			EventKey: fmt.Sprintf("refund-event-%s-%06d", suffix, order), Actor: domain.User{ID: f.actor.ID, Email: "owner@example.test"},
		})
		check(err)
		return res
	}
	collected := func(ws int, day time.Time) int64 {
		t.Helper()
		var cents int64
		check(f.pool.QueryRow(ctx, `SELECT COALESCE(SUM(cents), 0)::bigint FROM financial_tender_events
			WHERE workspace_id = $1 AND business_date = $2`, ws, day).Scan(&cents))
		return cents
	}
	till := func(when string, day time.Time, want int64) {
		t.Helper()
		if got := d.expected(day); got != want {
			t.Errorf("%s: the drawer expects %d, want %d", when, got, want)
		}
		if got := d.balance("1100"); got != want {
			t.Errorf("%s: books hold %d cash, want %d", when, got, want)
		}
	}

	// Monday: $100.00 float and a $20.00 cash payment. Counted and closed.
	d.open(mon, 10_000)
	stillOwed, _ := invoiced(mon) // $20.00 that is never paid or cancelled
	order := paid(mon, domain.PayCash)
	till("Monday", mon, 12_000)
	d.close(mon, 12_000)

	// Tuesday: the order is cancelled and the $20.00 handed back, once.
	d.open(tue, 12_000)
	if decline(order, tue).Replayed || !decline(order, tue).Replayed {
		t.Fatal("the second decline should repeat the first")
	}
	till("Tuesday after the refund", tue, 10_000)
	d.close(tue, 10_000)
	if cash, short := d.balance("1100"), d.balance("6235"); cash != 10_000 || short != 0 {
		t.Errorf("Tuesday closed: cash %d and over/short %d, want 10000 and 0", cash, short)
	}
	if m, u := collected(f.ws.ID, mon), collected(f.ws.ID, tue); m != 2_000 || u != -2_000 {
		t.Errorf("collected %d on Monday and %d on Tuesday, want 2000 and -2000", m, u)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoice_payment_returns WHERE workspace_id = $1`, f.ws.ID); n != 1 {
		t.Errorf("%d returned payments, want 1", n)
	}
	if m, u := collected(f.other.ID, mon), collected(f.other.ID, tue); m != 0 || u != 0 {
		t.Errorf("another business sees %d and %d", m, u)
	}

	// The report and the accountant's file agree with the drawer.
	for day, want := range map[time.Time]float64{mon: 20, tue: -20} {
		s, err := NewReportRepository(f.repos).Executive(ctx, f.ws.ID, day, day, day, day, day.AddDate(0, 0, 1))
		check(err)
		if s.Collected != want {
			t.Errorf("report for %s collected %.2f, want %.2f", day.Format(time.DateOnly), s.Collected, want)
		}
	}
	rows, err := AccountantPayments(ctx, f.pool, f.ws.ID, mon, tue, false)
	check(err)
	if len(rows) != 2 || rows[0].Kind != "payment" || rows[0].Cents != 2_000 || rows[1].Kind != "refund" || rows[1].Cents != -2_000 {
		t.Errorf("accountant payments: %+v", rows)
	}

	// Wednesday: paid and cancelled on one day nets to nothing.
	d.open(wed, 10_000)
	decline(paid(wed, domain.PayCash), wed)
	till("Wednesday", wed, 10_000)
	if got := collected(f.ws.ID, wed); got != 0 {
		t.Errorf("same-day refund: collected %d, want 0", got)
	}

	// A card payment given back on Thursday leaves the cash alone.
	card := paid(wed, domain.PayCard)
	d.open(thu, 10_000)
	decline(card, thu)
	till("Thursday", thu, 10_000)
	if w, h := collected(f.ws.ID, wed), collected(f.ws.ID, thu); w != 2_000 || h != -2_000 {
		t.Errorf("card: collected %d on Wednesday and %d on Thursday, want 2000 and -2000", w, h)
	}

	// The customer owes only the unpaid invoice, in every period, including
	// ones that end between a payment and its refund. A cancelled order's
	// payment and refund are not on the account.
	var customer int
	var owed int64
	check(f.pool.QueryRow(ctx, `SELECT customer_id FROM orders WHERE id = $1 AND workspace_id = $2`, stillOwed, f.ws.ID).Scan(&customer))
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1 AND customer_id <> $2`, f.ws.ID, customer); n != 0 {
		t.Fatalf("%d pickups are on another customer", n)
	}
	check(f.pool.QueryRow(ctx, `SELECT COALESCE(sum(round((i.amount - i.amount_paid) * 100)), 0)::bigint
		FROM invoices i JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
		WHERE i.workspace_id = $1 AND o.customer_id = $2 AND i.status = 'unpaid'`, f.ws.ID, customer).Scan(&owed))
	if owed != 2_000 {
		t.Fatalf("unpaid invoices total %d, want 2000", owed)
	}
	for _, p := range [][2]time.Time{{mon, mon}, {mon, tue}, {tue, tue}, {wed, wed}, {thu, thu}, {mon, thu}} {
		st, err := CustomerStatement(ctx, f.pool, f.ws.ID, customer, p[0], p[1])
		check(err)
		period := p[0].Format(time.DateOnly) + " to " + p[1].Format(time.DateOnly)
		opening := owed
		if p[0].Equal(mon) {
			opening = 0
		}
		if st.Opening != opening || st.Closing != owed || st.Paid != 0 || st.Refunded != 0 {
			t.Errorf("statement %s: opening %d, closing %d, paid %d, refunded %d; want %d, %d, 0, 0", period, st.Opening, st.Closing, st.Paid, st.Refunded, opening, owed)
		}
		for _, l := range st.Lines {
			if l.Kind != domain.StatementInvoice || l.Balance != owed {
				t.Errorf("statement %s: line %+v", period, l)
			}
		}
	}
	activity, err := NewCustomerRepository(f.repos).Activity(ctx, f.ws.ID, 10)
	check(err)
	if got := activity[customer].RecentMoney; len(got) != 0 {
		t.Errorf("recent money on the customer: %+v", got)
	}
}
