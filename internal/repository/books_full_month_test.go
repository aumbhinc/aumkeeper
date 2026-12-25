package repository

// Books 20 (#590), the whole month through the statements, against a real
// database. One business buys stock on purchase orders, receives it at an
// averaged cost and is billed for it, pays one bill, sells for cash, for
// cash and card together and on credit, collects part of the credit sale,
// cancels another credit sale, refunds part of a cash sale and pays an
// expense. After every event the journals balance, the trial balance
// agrees and assets equal liabilities plus equity plus profit. At month
// end the profit and loss and the balance sheet (from the same account
// balances the chart of accounts shows) match values worked out by hand,
// and each control account ties to its documents: payables to open bills,
// receivables to open invoices, inventory to the stock on hand at cost
// (less a known rounding gap, #578),
// cost of goods to the costs on the sales, and the dashboard's gross
// profit to the books. A second business in the same database stays empty.

import (
	"context"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

func TestBooksFullMonthStatementsReconcile(t *testing.T) {
	f := newPOFixture(t, "full-month")
	ctx := context.Background()
	pool := f.pool
	owner := int64(f.ws.CreatedBy)
	ws := int64(f.ws.ID)
	actor := domain.User{ID: f.ws.CreatedBy}

	// Sales and invoices are dated today by the app, so the month is the
	// current one: the opening is on its first day, everything else today.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)

	for _, w := range []int{f.ws.ID, f.other.ID} {
		if err := setTestRate(ctx, f.orders, w, 0); err != nil {
			t.Fatal(err)
		}
		if err := accounting.SeedCatalog(ctx, pool, int64(w)); err != nil {
			t.Fatal(err)
		}
	}
	checking := f.accountID(t, f.ws.ID, "1110")
	supplies := f.accountID(t, f.ws.ID, "6260")
	f.checkEvent(t, f.ws, today, "empty books")

	// 1. Opening: the owner puts $10,000.00 into checking.
	draft, err := accounting.SaveOpening(ctx, pool, ws, owner, accounting.Opening{
		Date:          monthStart,
		Assets:        []accounting.OpeningBalance{{AccountID: checking, Cents: 1000000}},
		Contributions: []accounting.OpeningBalance{{AccountID: f.accountID(t, f.ws.ID, "3100"), Cents: 1000000}},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, ws, owner, draft.Version); err != nil {
		t.Fatal(err)
	}
	f.checkEvent(t, f.ws, today, "after opening")

	// 2. Procurement. Beans sell for $6.00 and start with no stock and no
	// cost. Two purchase orders: ten at $3.00, then five at $4.00. Each is
	// received in full and billed on credit, and the first bill is paid.
	beans, err := NewProductRepository(f.repos).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "BEAN-" + suffix,
		Name: "Coffee beans", Unit: "each", Price: 6, Status: domain.ProductStatusActive}, actor)
	if err != nil {
		t.Fatal(err)
	}
	buy := func(label string, units int, unitCents int64) POBill {
		t.Helper()
		po, err := CreatePurchaseOrder(ctx, pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey(label),
			Lines: []POLineInput{{ProductID: beans.ID, Units: units, UnitCostCents: unitCents}}}, actor)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApprovePurchaseOrder(ctx, pool, f.ws.ID, po.ID, actor); err != nil {
			t.Fatal(err)
		}
		if _, err := f.receive(po, units, poKey(label+"-recv"), actor); err != nil {
			t.Fatal(err)
		}
		bill, err := RecordSupplierBill(ctx, pool, f.ws.ID, po.ID, POBillInput{Cents: int64(units) * unitCents,
			InvoiceRef: "INV-" + label + "-" + suffix, On: today, Key: poKey(label + "-bill")}, actor)
		if err != nil {
			t.Fatal(err)
		}
		f.checkEvent(t, f.ws, today, "after "+label)
		return bill
	}
	bill1 := buy("po1", 10, 300)
	buy("po2", 5, 400)
	if _, err := accounting.PayBills(ctx, pool, accounting.VendorPayment{WorkspaceID: ws, Ref: "chk-201-" + suffix, Date: today,
		PaymentAccountID: checking, Bills: []accounting.BillAmount{{BillKey: bill1.BillKey, Cents: 3000}}}, owner); err != nil {
		t.Fatal(err)
	}
	f.checkEvent(t, f.ws, today, "after supplier payment")
	beans, err = NewProductRepository(f.repos).Get(ctx, f.ws.ID, beans.ID)
	if err != nil {
		t.Fatal(err)
	}
	if beans.StockQuantity != 15 {
		t.Fatalf("beans on hand %d, want 15", beans.StockQuantity)
	}
	unitCost := domain.Cents(beans.Cost) // the averaged cost every sale below uses
	t.Logf("averaged bean cost after receiving: %d cents", unitCost)

	line := func(qty int) []domain.OrderItem { return []domain.OrderItem{{ProductID: beans.ID, Quantity: qty}} }
	cashSale := func(token string, qty int, pays []domain.InvoicePayment) domain.Order {
		t.Helper()
		o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: actor,
			Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: token + "-" + suffix, Items: line(qty)}, pays, f.ws.CreatedBy, today)
		if err != nil {
			t.Fatalf("sale %s: %v", token, err)
		}
		f.checkEvent(t, f.ws, today, "after "+token)
		return o
	}

	// 3. Cash sale: four beans, $24.00.
	s1 := cashSale("fm-cash", 4, []domain.InvoicePayment{{Amount: 24, Method: domain.PayCash}})
	// 4. Split payment: three beans, $18.00, $10.00 in cash and $8.00 by card.
	cashSale("fm-split", 3, []domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}, {Amount: 8, Method: domain.PayCard}})

	// 5. Credit sales to a customer. Five beans ($30.00) invoiced and $12.00
	// collected by card; two beans ($12.00) invoiced and then cancelled.
	cust, err := NewCustomerRepository(f.repos).Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, FirstName: "Rosa", LastName: "Diaz",
		Email: "rosa-" + suffix + "@example.test", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	creditSale := func(token string, qty int) (domain.Order, domain.Invoice) {
		t.Helper()
		o, err := f.orders.Create(ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: today, CreatedBy: actor,
			Status: domain.OrderStatusOpen, ClientToken: token + "-" + suffix, Items: line(qty)})
		if err != nil {
			t.Fatalf("order %s: %v", token, err)
		}
		inv, err := invoices.Create(ctx, f.ws.ID, o.ID, today, today.AddDate(0, 0, 30))
		if err != nil {
			t.Fatalf("invoice %s: %v", token, err)
		}
		f.checkEvent(t, f.ws, today, "after "+token)
		return o, inv
	}
	o3, inv3 := creditSale("fm-credit", 5)
	if _, err := invoices.AddPayment(ctx, f.ws.ID, inv3.ID, domain.InvoicePayment{PaidOn: today, Amount: 12, Method: domain.PayCard}, f.ws.CreatedBy); err != nil {
		t.Fatal(err)
	}
	f.checkEvent(t, f.ws, today, "after collection")
	// The five beans are handed over.
	if err := f.orders.SetStatus(ctx, f.ws.ID, o3.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	// Cancelling a credit sale is two steps: void its unpaid invoice, which
	// reverses the sale in the books, then cancel the order, which puts the
	// two beans back on the shelf.
	o4, inv4 := creditSale("fm-cancelled", 2)
	if err := invoices.SetStatus(ctx, f.ws.ID, inv4.ID, domain.InvoiceStatusVoid, today); err != nil {
		t.Fatal(err)
	}
	if err := f.orders.SetStatus(ctx, f.ws.ID, o4.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatal(err)
	}
	f.checkEvent(t, f.ws, today, "after cancellation")

	// 6. Refund: one bean of the cash sale comes back to the shelf, $6.00 in
	// cash.
	got, err := f.orders.Get(ctx, f.ws.ID, s1.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := domain.SaleReversal{Token: "fm-refund-" + suffix, Kind: domain.SaleRefund, Date: today, Reason: "Month test", Quote: true,
		Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}}}
	q, err := f.orders.ReverseSale(ctx, f.ws.ID, s1.ID, actor, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Quote, r.Confirmation = false, q.Confirmation
	if _, err := f.orders.ReverseSale(ctx, f.ws.ID, s1.ID, actor, r); err != nil {
		t.Fatal(err)
	}
	f.checkEvent(t, f.ws, today, "after refund")

	// 7. Operating expense: $42.17 of supplies paid from checking.
	if _, err := accounting.PostReceipt(ctx, pool, accounting.Receipt{WorkspaceID: ws, Key: "fm-supplies-" + suffix, Date: today,
		Vendor: "Office Depot", TotalCents: 4217, Splits: []accounting.Split{{AccountID: supplies, Cents: 4217}},
		Paid: true, PaymentAccountID: checking}, owner); err != nil {
		t.Fatal(err)
	}
	e := f.checkEvent(t, f.ws, today, "month end")

	// 8. The month worked out by hand. Beans sold and kept: 4 - 1 + 3 + 5 =
	// 11 (the cancelled two never count).
	//   sales      24.00 + 18.00 + 30.00 - 6.00      =  66.00
	//   COGS       11 beans at the averaged cost
	//   supplies   42.17
	//   cash       24.00 + 10.00 - 6.00              =  28.00
	//   card       8.00 + 12.00                      =  20.00
	//   checking   10,000.00 - 30.00 - 42.17         =  9,927.83
	//   receivable 30.00 - 12.00                     =  18.00
	//   payables   30.00 + 20.00 - 30.00             =  20.00
	//   inventory  50.00 bought less the cost of the 11 beans sold
	cogs := 11 * unitCost
	want := map[string]int64{
		"1100": 2800, "1141": 2000, "1110": 992783, "1150": 1800, "1160": 5000 - cogs,
		"2100": 2000, "3100": 1000000, "4090": 6600, "5100": cogs, "6260": 4217,
	}
	for code, cents := range want {
		if got := f.codeBalance(t, f.ws.ID, code); got != cents {
			t.Errorf("account %s: %d cents, want %d", code, got, cents)
		}
	}

	// Profit and loss and balance sheet, from the balances the chart of
	// accounts shows.
	_, groups, err := accounting.Balances(ctx, pool, ws, today)
	if err != nil {
		t.Fatal(err)
	}
	g := map[int]int64{}
	for _, gt := range groups {
		g[gt.Group] = gt.Total
	}
	profit := g[accounting.GroupRevenue] + g[accounting.GroupOtherIncome] - g[accounting.GroupCostOfGoods] -
		g[accounting.GroupOperatingExpense] - g[accounting.GroupOtherExpense]
	if wantProfit := 6600 - cogs - 4217; profit != wantProfit {
		t.Errorf("profit and loss: net %d cents, want %d", profit, wantProfit)
	}
	if g[accounting.GroupAssets] != g[accounting.GroupLiabilities]+g[accounting.GroupEquity]+profit {
		t.Errorf("balance sheet: assets %d, liabilities %d + equity %d + profit %d", g[accounting.GroupAssets], g[accounting.GroupLiabilities], g[accounting.GroupEquity], profit)
	}
	if g[accounting.GroupAssets] != e.assets || g[accounting.GroupLiabilities] != e.liabilities {
		t.Errorf("chart of accounts groups %v disagree with the ledger %+v", g, e)
	}

	// Payables tie to the open bills.
	open, err := accounting.OpenBills(ctx, pool, ws, today)
	if err != nil {
		t.Fatal(err)
	}
	var openBills int64
	for _, b := range open {
		openBills += b.OpenCents
	}
	if ap := f.codeBalance(t, f.ws.ID, "2100"); openBills != ap {
		t.Errorf("open bills %d cents, accounts payable %d", openBills, ap)
	}

	// Receivables tie to the open invoices.
	var invoiceOpen int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(round((amount - amount_paid) * 100)), 0)::bigint
		FROM invoices WHERE workspace_id = $1 AND status <> 'void'`, f.ws.ID).Scan(&invoiceOpen); err != nil {
		t.Fatal(err)
	}
	if ar := f.codeBalance(t, f.ws.ID, "1150"); ar != invoiceOpen {
		t.Errorf("receivables %d cents, open invoices %d", ar, invoiceOpen)
	}

	// Inventory ties to the stock on hand at its cost.
	beans, err = NewProductRepository(f.repos).Get(ctx, f.ws.ID, beans.ID)
	if err != nil {
		t.Fatal(err)
	}
	if beans.StockQuantity != 4 {
		t.Errorf("beans on hand %d, want 4 (15 bought, 11 sold and kept)", beans.StockQuantity)
	}
	// Known gap (#578): the averaged cost is kept to the cent, so each sale
	// takes its cost at $3.33 while the fifteen beans cost $50.00, not
	// 15 x $3.33 = $49.95. The difference stays in inventory even once
	// every bean is sold. The test pins it to its exact amount so it cannot
	// grow unnoticed; when the cost is kept more precisely, this fails on
	// purpose: replace it with onHand == books.
	onHand, books := int64(beans.StockQuantity)*domain.Cents(beans.Cost), f.codeBalance(t, f.ws.ID, "1160")
	if residue := 5000 - 15*unitCost; books-onHand != residue || residue != 5 {
		t.Errorf("inventory: %d on hand at %d cents is %d cents, the books hold %d; known rounding gap was 5 cents, now %d",
			beans.StockQuantity, domain.Cents(beans.Cost), onHand, books, books-onHand)
	}

	// The dashboard's gross profit agrees with the books.
	snap, err := readProfit(ctx, pool, f.ws.ID, monthStart, today)
	if err != nil {
		t.Fatal(err)
	}
	if gp, ok := snap.GrossProfit(); !ok || gp != 6600-cogs {
		t.Errorf("dashboard gross profit %d (known %v, snapshot %+v), books %d", gp, ok, snap, 6600-cogs)
	}

	// The other business has no postings at all.
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted`, f.other.ID); n != 0 {
		t.Errorf("other business has %d posted journals, want 0", n)
	}
}
