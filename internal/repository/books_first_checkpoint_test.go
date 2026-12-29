package repository

// Books 20 (#590), the issue's first checkpoint, against a real database:
// the owner puts in $45,000.00, buys $1,000.00 of stock on credit, sells
// goods that cost $300.00 for $500.00 cash and pays the supplier $600.00.
// After every event the posted journals balance, the trial balance agrees
// on both sides and assets equal liabilities plus equity plus profit. At
// the checkpoint the books hold exactly what the issue works out by hand:
// cash $44,900.00, inventory $700.00, payables $400.00, equity including
// profit $45,200.00 and assets $45,600.00. A second business in the same
// database stays empty.

import (
	"context"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// groupBalance is the total of one account group's balances on their
// normal side, in cents, from the posted journals of one business.
func (f posFixture) groupBalance(t *testing.T, ws, group int) int64 {
	t.Helper()
	var n int64
	if err := f.pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(CASE WHEN a.normal_side = 'debit' THEN l.debit_cents - l.credit_cents ELSE l.credit_cents - l.debit_cents END), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted AND a.account_group = $2`, ws, group).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// equation is the accounting equation for one business: its assets, its
// liabilities, and its equity including the profit not yet closed into it.
type equation struct{ assets, liabilities, equity int64 }

func (f posFixture) equation(t *testing.T, ws int) equation {
	t.Helper()
	profit := f.groupBalance(t, ws, accounting.GroupRevenue) + f.groupBalance(t, ws, accounting.GroupOtherIncome) -
		f.groupBalance(t, ws, accounting.GroupCostOfGoods) - f.groupBalance(t, ws, accounting.GroupOperatingExpense) -
		f.groupBalance(t, ws, accounting.GroupOtherExpense)
	return equation{
		assets:      f.groupBalance(t, ws, accounting.GroupAssets),
		liabilities: f.groupBalance(t, ws, accounting.GroupLiabilities),
		equity:      f.groupBalance(t, ws, accounting.GroupEquity) + profit,
	}
}

// checkEvent holds after every event: balanced journals, an agreeing trial
// balance, and assets = liabilities + equity including profit.
func (f posFixture) checkEvent(t *testing.T, ws domain.Workspace, asOf time.Time, when string) equation {
	t.Helper()
	f.booksBalanceAsOf(t, ws, asOf, when)
	e := f.equation(t, ws.ID)
	if e.assets != e.liabilities+e.equity {
		t.Fatalf("%s: assets %d cents, liabilities %d + equity %d = %d", when, e.assets, e.liabilities, e.equity, e.liabilities+e.equity)
	}
	return e
}

func TestBooksFirstCheckpoint(t *testing.T) {
	f := newPOSFixture(t, "first-checkpoint")
	ctx := context.Background()
	pool := f.pool
	owner := int64(f.ws.CreatedBy)
	ws := int64(f.ws.ID)

	// Sales are dated today by the app, so the opening is dated on the
	// first day of this month and everything else today.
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
	inventory := f.accountID(t, f.ws.ID, accounting.CodeInventory)
	f.checkEvent(t, f.ws, today, "empty books")

	// 1. The owner puts $45,000.00 into the business's bank account.
	draft, err := accounting.SaveOpening(ctx, pool, ws, owner, accounting.Opening{
		Date:          monthStart,
		Assets:        []accounting.OpeningBalance{{AccountID: checking, Cents: 4500000}},
		Contributions: []accounting.OpeningBalance{{AccountID: f.accountID(t, f.ws.ID, "3100"), Cents: 4500000}},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, ws, owner, draft.Version); err != nil {
		t.Fatal(err)
	}
	if e := f.checkEvent(t, f.ws, today, "after capital"); e.assets != 4500000 || e.equity != 4500000 {
		t.Fatalf("after capital: %+v, want assets and equity 4500000", e)
	}

	// 2. $1,000.00 of stock bought on credit.
	billKey := "stock-" + suffix
	if _, err := accounting.PostReceipt(ctx, pool, accounting.Receipt{WorkspaceID: ws, Key: billKey, Date: today,
		Vendor: "Valley Wholesale", TotalCents: 100000, Splits: []accounting.Split{{AccountID: inventory, Cents: 100000}}}, owner); err != nil {
		t.Fatal(err)
	}
	if e := f.checkEvent(t, f.ws, today, "after stock on credit"); e.assets != 4600000 || e.liabilities != 100000 {
		t.Fatalf("after stock on credit: %+v, want assets 4600000, liabilities 100000", e)
	}

	// 3. Goods that cost $300.00 sold for $500.00 cash at the counter.
	goods := f.product(t, f.ws, "CRATE", 500, 300)
	if _, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: domain.User{ID: f.ws.CreatedBy},
		Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "fc-s1-" + suffix, Items: []domain.OrderItem{{ProductID: goods.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 500, Method: domain.PayCash}}, f.ws.CreatedBy, today); err != nil {
		t.Fatal(err)
	}
	if e := f.checkEvent(t, f.ws, today, "after cash sale"); e.equity != 4520000 {
		t.Fatalf("after cash sale: %+v, want equity including profit 4520000", e)
	}

	// 4. $600.00 paid to the supplier from the bank account. A replay of
	// the same payment posts nothing new.
	pay := accounting.VendorPayment{WorkspaceID: ws, Ref: "chk-1-" + suffix, Date: today, PaymentAccountID: checking,
		Bills: []accounting.BillAmount{{BillKey: billKey, Cents: 60000}}}
	if _, err := accounting.PayBills(ctx, pool, pay, owner); err != nil {
		t.Fatal(err)
	}
	if p, err := accounting.PayBills(ctx, pool, pay, owner); err != nil || !p.Replayed {
		t.Fatalf("replayed supplier payment: %+v, %v", p, err)
	}
	e := f.checkEvent(t, f.ws, today, "checkpoint")

	// The checkpoint, worked out by hand:
	//   cash      45,000.00 - 600.00 + 500.00 = 44,900.00  (checking 44,400.00, till 500.00)
	//   inventory  1,000.00 - 300.00          =    700.00
	//   payables   1,000.00 - 600.00          =    400.00
	//   equity    45,000.00 + 500.00 - 300.00 = 45,200.00  (capital plus profit)
	//   assets    44,900.00 + 700.00          = 45,600.00  (= 400.00 + 45,200.00)
	if cash := f.codeBalance(t, f.ws.ID, "1100") + f.codeBalance(t, f.ws.ID, "1110"); cash != 4490000 {
		t.Errorf("cash %d cents, want 4490000", cash)
	}
	want := map[string]int64{"1100": 50000, "1110": 4440000, "1160": 70000, "2100": 40000, "3100": 4500000, "4090": 50000, "5100": 30000}
	for code, cents := range want {
		if got := f.codeBalance(t, f.ws.ID, code); got != cents {
			t.Errorf("account %s: %d cents, want %d", code, got, cents)
		}
	}
	if e != (equation{assets: 4560000, liabilities: 40000, equity: 4520000}) {
		t.Errorf("checkpoint %+v, want assets 4560000, liabilities 40000, equity including profit 4520000", e)
	}

	// Payables agree with the open bill.
	open, err := accounting.OpenBills(ctx, pool, ws, today)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].OpenCents != 40000 {
		t.Errorf("open bills %+v, want one bill with 40000 cents open", open)
	}

	// The other business has no postings at all.
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted`, f.other.ID); n != 0 {
		t.Errorf("other business has %d posted journals, want 0", n)
	}
	if other := f.equation(t, f.other.ID); other != (equation{}) {
		t.Errorf("other business %+v, want empty books", other)
	}
}
