package repository

// Books 20 (#590), the rest of the month that does not need the golden path
// test: an opening balance, a supplier bill with a vendor credit and a part
// payment, a paid receipt, a counter sale, an online pickup order paid at
// pickup, a paid pay run, and the period closed at the end. After each step
// every posted journal balances and the trial balance agrees on both sides.
// At the end each account is checked against values worked out by hand, to
// the cent, and each workflow is tied back to its own documents.
//
// Two workflows do not reach the ledger on main yet, and the test pins each
// gap to its exact amount so it cannot grow unnoticed:
//   - an online pickup order posts revenue and payment, but never the cost of
//     the goods that left stock (COGS and inventory stay unrelieved);
//   - a paid pay run posts nothing (#582).
// When either is fixed, its "known gap" assertion fails on purpose: replace it
// with the tie-out written next to it.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// codeBalance is an account's balance on its normal side, in cents, from the
// posted journals of one business.
func (f posFixture) codeBalance(t *testing.T, ws int, code string) int64 {
	t.Helper()
	var n int64
	if err := f.pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(CASE WHEN a.normal_side = 'debit' THEN l.debit_cents - l.credit_cents ELSE l.credit_cents - l.debit_cents END), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted AND a.code = $2`, ws, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// accountID is the id of the active account with code in one business.
func (f posFixture) accountID(t *testing.T, ws int, code string) int64 {
	t.Helper()
	var id int64
	if err := f.pool.QueryRow(context.Background(),
		`SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = $2 AND active`, ws, code).Scan(&id); err != nil {
		t.Fatalf("account %s: %v", code, err)
	}
	return id
}

// booksBalanceAsOf is checkBooksBalance for any as-of date.
func (f posFixture) booksBalanceAsOf(t *testing.T, ws domain.Workspace, asOf time.Time, when string) accounting.TrialBalance {
	t.Helper()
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
	tb, err := accounting.TrialBalanceAsOf(context.Background(), f.pool, int64(ws.ID), int64(ws.CreatedBy), asOf)
	if err != nil {
		t.Fatalf("%s: trial balance: %v", when, err)
	}
	if tb.TotalDebit != tb.TotalCredit {
		t.Fatalf("%s: trial balance debits %d, credits %d", when, tb.TotalDebit, tb.TotalCredit)
	}
	return tb
}

func TestBooksMonthPurchasesPickupPayrollAndClose(t *testing.T) {
	f := newPOSFixture(t, "month-workflows")
	ctx := context.Background()
	pool := f.pool
	owner := int64(f.ws.CreatedBy)
	ws := int64(f.ws.ID)

	// Pickup orders, invoices and handoffs are dated today by the app, so
	// the month is the current one: everything else is dated on its first
	// day or today, never later.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)

	for _, w := range []int{f.ws.ID, f.other.ID} {
		if err := f.orders.SetTaxRate(ctx, w, 0); err != nil {
			t.Fatal(err)
		}
		if err := accounting.SeedCatalog(ctx, pool, int64(w)); err != nil {
			t.Fatal(err)
		}
	}
	checking := f.accountID(t, f.ws.ID, "1110")
	inventory := f.accountID(t, f.ws.ID, accounting.CodeInventory)
	supplies := f.accountID(t, f.ws.ID, "6260")
	f.booksBalanceAsOf(t, f.ws, today, "empty books")

	// 1. Opening: $2,000.00 in checking, put in by the owner.
	draft, err := accounting.SaveOpening(ctx, pool, ws, owner, accounting.Opening{
		Date:          monthStart,
		Assets:        []accounting.OpeningBalance{{AccountID: checking, Cents: 200000}},
		Contributions: []accounting.OpeningBalance{{AccountID: f.accountID(t, f.ws.ID, "3100"), Cents: 200000}},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, ws, owner, draft.Version); err != nil {
		t.Fatal(err)
	}
	f.booksBalanceAsOf(t, f.ws, today, "after opening")

	// 2. Supplier purchase: a $500.00 stock bill on credit, $25.00 of it sent
	// back, $300.00 paid by check, and $42.17 of supplies paid from checking.
	billKey := "valley-" + suffix
	if _, err := accounting.PostReceipt(ctx, pool, accounting.Receipt{WorkspaceID: ws, Key: billKey, Date: monthStart,
		Vendor: "Valley Wholesale", TotalCents: 50000, Splits: []accounting.Split{{AccountID: inventory, Cents: 50000}}}, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApplyVendorCredit(ctx, pool, accounting.VendorCredit{WorkspaceID: ws, Ref: "rtn-" + suffix, Date: today,
		BillKey: billKey, Cents: 2500, AccountID: inventory}, owner); err != nil {
		t.Fatal(err)
	}
	pay := accounting.VendorPayment{WorkspaceID: ws, Ref: "chk-101-" + suffix, Date: today, PaymentAccountID: checking,
		Bills: []accounting.BillAmount{{BillKey: billKey, Cents: 30000}}}
	if _, err := accounting.PayBills(ctx, pool, pay, owner); err != nil {
		t.Fatal(err)
	}
	receipt := accounting.Receipt{WorkspaceID: ws, Key: "supplies-" + suffix, Date: today, Vendor: "Office Depot",
		TotalCents: 4217, Splits: []accounting.Split{{AccountID: supplies, Cents: 4217}}, Paid: true, PaymentAccountID: checking}
	if _, err := accounting.PostReceipt(ctx, pool, receipt, owner); err != nil {
		t.Fatal(err)
	}
	// Replays post nothing new.
	if p, err := accounting.PayBills(ctx, pool, pay, owner); err != nil || !p.Replayed {
		t.Fatalf("replayed vendor payment: %+v, %v", p, err)
	}
	if p, err := accounting.PostReceipt(ctx, pool, receipt, owner); err != nil || !p.Replayed {
		t.Fatalf("replayed receipt: %+v, %v", p, err)
	}
	f.booksBalanceAsOf(t, f.ws, today, "after purchases")

	// The other business buys from the same vendor in the same database.
	if _, err := accounting.PostReceipt(ctx, pool, accounting.Receipt{WorkspaceID: int64(f.other.ID), Key: billKey, Date: monthStart,
		Vendor: "Valley Wholesale", TotalCents: 99900,
		Splits: []accounting.Split{{AccountID: f.accountID(t, f.other.ID, accounting.CodeInventory), Cents: 99900}}}, int64(f.other.CreatedBy)); err != nil {
		t.Fatal(err)
	}

	// 3. Counter sale: 3 soaps at $10.00 (cost $4.00), paid in cash.
	soap := f.product(t, f.ws, "SOAP", 10, 4)
	if _, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: domain.User{ID: f.ws.CreatedBy},
		Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "mw-s1-" + suffix, Items: []domain.OrderItem{{ProductID: soap.ID, Quantity: 3}}},
		[]domain.InvoicePayment{{Amount: 30, Method: domain.PayCash}}, f.ws.CreatedBy, today); err != nil {
		t.Fatal(err)
	}
	f.booksBalanceAsOf(t, f.ws, today, "after counter sale")

	// 4. Online pickup order: 2 teas at $5.00 (cost $2.00), accepted,
	// prepared, ready, invoiced, paid by card at the counter, collected.
	slug := "month-" + suffix
	if err := SaveStorefront(ctx, pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Month", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 2, 40, 'active', true, true, 5) RETURNING id`, f.ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	pickup, err := CreateGuestPickup(ctx, pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee",
		Email: "ana-" + suffix + "@example.test", Phone: "555-0100", Token: "month-workflows-pickup-token-" + suffix,
		ExpectedCents: 1000, UnitPrices: []int64{500}, Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	flow := NewPickupWorkflowRepository(New(pool))
	actor := domain.User{ID: f.ws.CreatedBy}
	step := func(action string, version int) {
		t.Helper()
		a := PickupAction{Action: action, Version: version, EventKey: fmt.Sprintf("mw-%s-%s", action, suffix), Actor: actor}
		if action == "accept" {
			a.EstimateMinutes = 15
		}
		if _, err := flow.Transition(ctx, f.ws.ID, pickup.ID, a); err != nil {
			t.Fatalf("pickup %s: %v", action, err)
		}
	}
	step("accept", 0)
	step("prepare", 1)
	step("ready", 2)
	invoices := NewInvoiceRepository(f.repos)
	inv, err := invoices.Create(ctx, f.ws.ID, pickup.ID, today, today)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 10, Method: domain.PayCard}, f.ws.CreatedBy); err != nil {
		t.Fatal(err)
	}
	step("collect", 3)
	f.booksBalanceAsOf(t, f.ws, today, "after pickup")
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted AND source_key LIKE 'invoice-payment:%'`, f.ws.ID); n != 1 {
		t.Errorf("pickup payment journals: %d, want 1", n)
	}

	// 5. Payroll: one week for one cashier, $795.50 gross, paid today.
	var ann int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, wage, payment_frequency, status)
		VALUES ($1, 'Ann', 'Lee', 'Cashier', $2, 18.50, 'hourly', 'active') RETURNING id`, f.ws.ID, "ann-"+suffix+"@example.test").Scan(&ann); err != nil {
		t.Fatal(err)
	}
	payroll := NewPayrollRepository(f.repos)
	run, err := payroll.Create(ctx, domain.PayrollRun{WorkspaceID: f.ws.ID, PeriodStart: today.AddDate(0, 0, -13), PeriodEnd: today.AddDate(0, 0, -7),
		TotalGross: 795.5, Lines: []domain.PayrollLine{{StaffID: ann, Name: "Ann Lee", PayType: "hourly", Rate: 18.5, RegularHours: 40, OvertimeHours: 2, Gross: 795.5}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := payroll.MarkPaid(ctx, f.ws.ID, run.ID, today); err != nil {
		t.Fatal(err)
	}
	f.booksBalanceAsOf(t, f.ws, today, "after payroll")

	// 6. Each account against values worked out by hand.
	//   checking  2,000.00 - 300.00 - 42.17          = 1,657.83
	//   cash      30.00 (soap sale)
	//   clearing  10.00 (pickup card payment)
	//   inventory 500.00 - 25.00 - 12.00 (soap cost)  = 463.00  (- 4.00 tea cost: gap)
	//   payables  500.00 - 25.00 - 300.00             = 175.00
	//   capital   2,000.00
	//   sales     30.00 + 10.00                       = 40.00
	//   COGS      12.00                                        (+ 4.00 tea cost: gap)
	//   supplies  42.17
	//   wages     0.00                                         (795.50: gap, #582)
	want := map[string]int64{
		"1110": 165783, "1100": 3000, "1141": 1000, "1150": 0, "1160": 46300,
		"2100": 17500, "3100": 200000, "4090": 4000, "5100": 1200, "6260": 4217, "6100": 0,
	}
	for code, cents := range want {
		if got := f.codeBalance(t, f.ws.ID, code); got != cents {
			t.Errorf("account %s: %d cents, want %d", code, got, cents)
		}
	}
	tb := f.booksBalanceAsOf(t, f.ws, today, "month end")
	if tb.TotalDebit != 221500 {
		t.Errorf("trial balance total %d, want 221500 (debits = credits = 2,215.00)", tb.TotalDebit)
	}

	// 7. Each workflow against its own documents.
	open, err := accounting.OpenBills(ctx, pool, ws, today)
	if err != nil {
		t.Fatal(err)
	}
	var openCents int64
	for _, b := range open {
		openCents += b.OpenCents
	}
	if ap := f.codeBalance(t, f.ws.ID, "2100"); openCents != ap || len(open) != 1 {
		t.Errorf("open bills %d cents across %d bills, accounts payable %d", openCents, len(open), ap)
	}
	var orderCents, paidCents, invoiceOpen int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(round(total * 100)), 0)::bigint FROM orders WHERE workspace_id = $1`, f.ws.ID).Scan(&orderCents); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(round(amount * 100)), 0)::bigint FROM invoice_payments WHERE workspace_id = $1`, f.ws.ID).Scan(&paidCents); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(round((amount - amount_paid) * 100)), 0)::bigint FROM invoices WHERE workspace_id = $1`, f.ws.ID).Scan(&invoiceOpen); err != nil {
		t.Fatal(err)
	}
	if sales := f.codeBalance(t, f.ws.ID, "4090"); sales != orderCents {
		t.Errorf("sales %d cents, orders %d", sales, orderCents)
	}
	if tenders := f.codeBalance(t, f.ws.ID, "1100") + f.codeBalance(t, f.ws.ID, "1141"); tenders != paidCents {
		t.Errorf("cash and card clearing %d cents, payments recorded %d", tenders, paidCents)
	}
	if ar := f.codeBalance(t, f.ws.ID, "1150"); ar != invoiceOpen {
		t.Errorf("receivables %d cents, open invoices %d", ar, invoiceOpen)
	}
	var soldCost, postedCost int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM((i.unit_cost_snapshot * 100)::bigint * i.quantity * i.pack_units), 0)::bigint
		FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1`, f.ws.ID).Scan(&soldCost); err != nil {
		t.Fatal(err)
	}
	postedCost = f.codeBalance(t, f.ws.ID, "5100")
	// Known gap: the pickup order's $4.00 of cost never posts. When it does,
	// replace this with: postedCost == soldCost.
	if soldCost-postedCost != 400 {
		t.Errorf("known gap changed: goods sold cost %d cents, COGS posted %d (gap was 400, the pickup order's tea)", soldCost, postedCost)
	}
	var grossPaid int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(round(total_gross * 100)), 0)::bigint FROM payroll_runs WHERE workspace_id = $1 AND status = 'paid'`, f.ws.ID).Scan(&grossPaid); err != nil {
		t.Fatal(err)
	}
	// Known gap (#582): a paid run posts no journal. When it does, replace
	// this with: wages (6100) == grossPaid, net of what is still owed.
	if wages := f.codeBalance(t, f.ws.ID, "6100"); grossPaid != 79550 || wages != 0 {
		t.Errorf("known gap changed: paid gross %d cents, wages posted %d (gap was 79550)", grossPaid, wages)
	}

	// The other business's bill shows up only in its own books.
	if ap := f.codeBalance(t, f.other.ID, "2100"); ap != 99900 {
		t.Errorf("other business payables %d, want 99900", ap)
	}
	f.booksBalanceAsOf(t, f.other, today, "other business month end")

	// 8. Period close: the owner closes the month through today. Nothing can
	// post into it afterwards, and the closed books do not move.
	if err := accounting.CloseBooks(ctx, pool, ws, owner, today); err != nil {
		t.Fatal(err)
	}
	late := accounting.Receipt{WorkspaceID: ws, Key: "late-" + suffix, Date: today, Vendor: "Office Depot",
		TotalCents: 999, Splits: []accounting.Split{{AccountID: supplies, Cents: 999}}, Paid: true, PaymentAccountID: checking}
	if _, err := accounting.PostReceipt(ctx, pool, late, owner); !errors.Is(err, accounting.ErrPeriodClosed) {
		t.Errorf("receipt into a closed period: %v, want ErrPeriodClosed", err)
	}
	if after := f.booksBalanceAsOf(t, f.ws, today, "after close"); after.TotalDebit != tb.TotalDebit {
		t.Errorf("closed books moved: %d, was %d", after.TotalDebit, tb.TotalDebit)
	}
}
