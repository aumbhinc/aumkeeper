package repository

// #1538: the tax on supplier bills, from the order to the profit, against a
// real database. What a bill owes, what the stock is worth, what a sale cost
// and what can be claimed back have to agree in all three treatments.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

type taxBuyer struct {
	poFixture
	t         *testing.T
	treatment string
	today     time.Time
}

func newTaxBuyer(t *testing.T, treatment string) *taxBuyer {
	t.Helper()
	b := &taxBuyer{poFixture: newPOFixture(t, "ptax"), t: t, today: time.Now().UTC().Truncate(24 * time.Hour)}
	if err := setTestRate(context.Background(), b.orders, b.ws.ID, 13); err != nil {
		t.Fatal(err)
	}
	b.choose(treatment)
	return b
}

// choose saves the setting as the owner, through the recorded path.
func (b *taxBuyer) choose(treatment string) {
	b.t.Helper()
	r := NewFinanceRepository(b.repos)
	s, err := r.Get(context.Background(), b.ws.ID)
	if err != nil {
		b.t.Fatal(err)
	}
	s.PurchaseTax = treatment
	if err := r.Save(context.Background(), b.ws.ID, b.actor.ID, s); err != nil {
		b.t.Fatal(err)
	}
	b.treatment = treatment
}

func (b *taxBuyer) input(label string, cents int64, tax *int64) POBillInput {
	return POBillInput{Cents: cents, TaxCents: tax, TaxTreatment: b.treatment, On: b.today, Key: poKey(label)}
}

func (b *taxBuyer) bill(po PurchaseOrder, in POBillInput) (POBill, error) {
	return RecordSupplierBill(context.Background(), b.pool, b.ws.ID, po.ID, in, b.actor)
}

// arrive orders units of p at cents each and receives them all.
func (b *taxBuyer) arrive(p domain.Product, units int, cents int64) PurchaseOrder {
	b.t.Helper()
	po := b.order(b.t, p, units, cents)
	if _, err := b.receive(po, units, poKey("arrive"), b.actor); err != nil {
		b.t.Fatal(err)
	}
	return po
}

func (b *taxBuyer) pay(bill POBill, cents int64) error {
	b.t.Helper()
	accounts, err := PayAccounts(context.Background(), b.pool, b.ws.ID)
	if err != nil {
		b.t.Fatal(err)
	}
	_, err = PaySupplierBill(context.Background(), b.pool, b.ws.ID, bill.POID,
		SupplierPayInput{BillID: bill.ID, Cents: cents, AccountID: accounts[1].ID, On: b.today, Key: poKey("pay")}, b.actor)
	return err
}

func (b *taxBuyer) balances(codes ...string) map[string]int64 {
	b.t.Helper()
	b.checkEvent(b.t, b.ws, b.today, "balances")
	out := map[string]int64{}
	for _, c := range codes {
		if n := b.codeBalance(b.t, b.ws.ID, c); n != 0 {
			out[c] = n
		}
	}
	return out
}

func (b *taxBuyer) expect(when string, want map[string]int64) {
	b.t.Helper()
	got := b.balances("1100", "1110", "1160", "1205", "2100", "2130", "4090", "5100")
	if fmt.Sprint(got) != fmt.Sprint(want) {
		b.t.Errorf("%s, %s:\n got %v\nwant %v", b.treatment, when, got, want)
	}
}

// shelf is the stock on hand at its recorded cost.
func (b *taxBuyer) shelf() (cents int64) {
	b.t.Helper()
	if err := b.pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(round(stock_quantity * cost * 100)), 0)::bigint FROM products WHERE workspace_id = $1`, b.ws.ID).Scan(&cents); err != nil {
		b.t.Fatal(err)
	}
	return cents
}

// report is the tax report, checked against the two accounts.
func (b *taxBuyer) report() accounting.TaxOnBooks {
	b.t.Helper()
	r, err := NewReportRepository(b.repos).TaxOnBooks(context.Background(), b.ws.ID, b.today.AddDate(0, 0, -60), b.today.AddDate(0, 0, 60))
	if err != nil {
		b.t.Fatal(err)
	}
	if books := b.codeBalance(b.t, b.ws.ID, "2130") - b.codeBalance(b.t, b.ws.ID, "1205"); r.NetCents()+r.OtherCents != books {
		b.t.Errorf("%s: report %+v, accounts net %d", b.treatment, r, books)
	}
	return r
}

func typedTax(n int64) *int64 { return &n }

// Ten units at Rs 100 and 13% on top: a bill of 1,130. Half paid, four sold
// at 200 plus 13%, one returned.
func TestPurchaseTaxFromOrderToProfit(t *testing.T) {
	for _, tc := range []struct {
		treatment string
		unit      int64 // the cost the owner is told to type
		tax       *int64
		billed    map[string]int64
		sold      map[string]int64
		profit    int64
	}{
		{"recoverable", 10000, typedTax(13000),
			map[string]int64{"1160": 100000, "1205": 13000, "2100": 113000},
			map[string]int64{"1100": 67800, "1110": -50000, "1160": 70000, "1205": 13000, "2100": 63000, "2130": 7800, "4090": 60000, "5100": 30000}, 30000},
		{"in_cost", 11300, typedTax(13000),
			map[string]int64{"1160": 113000, "2100": 113000},
			map[string]int64{"1100": 67800, "1110": -50000, "1160": 79100, "2100": 63000, "2130": 7800, "4090": 60000, "5100": 33900}, 26100},
		{"unset", 11300, nil,
			map[string]int64{"1160": 113000, "2100": 113000},
			map[string]int64{"1100": 67800, "1110": -50000, "1160": 79100, "2100": 63000, "2130": 7800, "4090": 60000, "5100": 33900}, 26100},
	} {
		t.Run(tc.treatment, func(t *testing.T) {
			ctx := context.Background()
			b := newTaxBuyer(t, tc.treatment)
			p, err := NewProductRepository(b.repos).Create(ctx, domain.Product{WorkspaceID: b.ws.ID, SKU: "SHAWL", Name: "Shawl", Unit: "each", Price: 200, Status: domain.ProductStatusActive}, b.actor)
			if err != nil {
				t.Fatal(err)
			}
			po := b.arrive(p, 10, tc.unit)
			b.expect("received, no bill", map[string]int64{})
			bill, err := b.bill(po, b.input("bill", 113000, tc.tax))
			if err != nil {
				t.Fatal(err)
			}
			b.expect("billed", tc.billed)
			if shelf := b.shelf(); shelf != tc.billed["1160"] {
				t.Errorf("shelf %d, inventory account %d", shelf, tc.billed["1160"])
			}
			rec, err := ReconcilePurchaseOrder(ctx, b.pool, b.ws.ID, po.ID)
			if err != nil || rec.UnbilledCents != 0 || rec.BilledCents != 113000 {
				t.Errorf("order after its whole bill: %+v, %v", rec, err)
			}
			bal, err := SupplierBalanceFor(ctx, b.pool, b.ws.ID, b.supplier.ID)
			if err != nil || bal.OwedCents != 113000 || bal.UnbilledReceivedCents != 0 {
				t.Errorf("supplier balance: %+v, %v", bal, err)
			}
			if err := b.pay(bill, 50000); err != nil {
				t.Fatal(err)
			}
			if err := b.pay(bill, 63001); !errors.Is(err, ErrPayMoreThanOwed) {
				t.Errorf("paid more than the total owed: %v", err)
			}

			sale, err := b.orders.CreateSale(ctx, domain.Order{WorkspaceID: b.ws.ID, OrderDate: b.today, CreatedBy: b.actor, Status: domain.OrderStatusOpen,
				WalkIn: true, ClientToken: poKey("sale"), Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 4}}},
				[]domain.InvoicePayment{{Amount: 904, Method: domain.PayCash}}, b.actor.ID, b.today)
			if err != nil {
				t.Fatal(err)
			}
			got, err := b.orders.Get(ctx, b.ws.ID, sale.ID)
			if err != nil {
				t.Fatal(err)
			}
			back := domain.SaleReversal{Token: poKey("back"), Kind: domain.SaleRefund, Date: b.today, Reason: "Returned", Quote: true,
				Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}}}
			q, err := b.orders.ReverseSale(ctx, b.ws.ID, sale.ID, b.actor, back)
			if err != nil {
				t.Fatal(err)
			}
			back.Quote, back.Confirmation = false, q.Confirmation
			if _, err := b.orders.ReverseSale(ctx, b.ws.ID, sale.ID, b.actor, back); err != nil {
				t.Fatal(err)
			}
			b.expect("sold and one returned", tc.sold)
			if shelf := b.shelf(); shelf != tc.sold["1160"] {
				t.Errorf("shelf %d, inventory account %d", shelf, tc.sold["1160"])
			}
			snap, err := readProfit(ctx, b.pool, b.ws.ID, b.today, b.today)
			if gp, ok := snap.GrossProfit(); err != nil || !ok || gp != tc.profit {
				t.Errorf("gross profit %d (known %v), want %d, %v", gp, ok, tc.profit, err)
			}
			r := b.report()
			if want := (accounting.TaxOnBooks{CollectedCents: 7800, RecoverableCents: tc.sold["1205"]}); r != want {
				t.Errorf("report %+v, want %+v", r, want)
			}
			cf, err := accounting.CashFlowFor(ctx, b.pool, int64(b.ws.ID), int64(b.actor.ID), b.today, b.today)
			if err != nil || cf.Net != 17800 || cf.Section(accounting.CashOperating).Net != 17800 {
				t.Errorf("cash flow: %+v, %v", cf, err)
			}
			if a := (accounting.Account{Code: accounting.CodeRecoverableTax, Group: accounting.GroupAssets}); accounting.CashActivityOf(a) != accounting.CashOperating {
				t.Error("recoverable tax is not an operating item")
			}
		})
	}
}

// The same random month under each treatment. Tax that is claimed back
// changes only what is owed and the tax account; tax in the cost changes
// nothing at all against a bill with no tax on it.
func TestPurchaseTaxRandomMonth(t *testing.T) {
	codes := []string{"1100", "1110", "1160", "1205", "2100", "2130", "4090", "5100"}
	for seed := int64(1538); seed < 1541; seed++ {
		type month struct {
			accounts           map[string]int64
			shelf, tax, landed int64
		}
		run := func(treatment string) month {
			ctx := context.Background()
			b, rnd := newTaxBuyer(t, treatment), rand.New(rand.NewSource(seed))
			var m month
			for i := range 6 {
				p := b.poProduct(t, fmt.Sprintf("R%d", i), 0, 0, 0)
				for range 1 + rnd.Intn(2) {
					units, unit := 1+rnd.Intn(40), int64(1+rnd.Intn(300))
					goods := int64(units) * unit
					tax := rnd.Int63n(goods/3 + 2)
					po := b.arrive(p, units, unit)
					// The bill comes in one or two parts.
					first := goods
					if goods > 1 && rnd.Intn(2) == 0 {
						first = 1 + rnd.Int63n(goods-1)
					}
					for _, part := range []int64{first, goods - first} {
						if part == 0 {
							continue
						}
						share := tax * part / goods
						total, in := part, (*int64)(nil)
						switch treatment {
						case domain.PurchaseTaxRecoverable:
							total, in = part+share, typedTax(share)
						case domain.PurchaseTaxInCost:
							in = typedTax(min(share, part))
						}
						bill, err := b.bill(po, b.input("month", total, in))
						if err != nil {
							t.Fatalf("seed %d %s: %v", seed, treatment, err)
						}
						m.landed += part
						m.tax += share
						if err := b.pay(bill, total); err != nil {
							t.Fatal(err)
						}
					}
					qty := 1 + rnd.Intn(units)
					if _, err := b.orders.CreateSale(ctx, domain.Order{WorkspaceID: b.ws.ID, OrderDate: b.today, CreatedBy: b.actor, Status: domain.OrderStatusOpen,
						WalkIn: true, ClientToken: poKey("rs"), Items: []domain.OrderItem{{ProductID: p.ID, Quantity: qty}}},
						[]domain.InvoicePayment{{Amount: float64(domain.SaleTax{Rate: 13}.On(int64(qty)*500)+int64(qty)*500) / 100, Method: domain.PayCash}}, b.actor.ID, b.today); err != nil {
						t.Fatal(err)
					}
				}
			}
			m.accounts, m.shelf = b.balances(codes...), b.shelf()
			if m.accounts["1160"]+m.accounts["5100"] != m.landed {
				t.Errorf("seed %d %s: inventory %d + cost of goods %d is not the %d of goods bought", seed, treatment, m.accounts["1160"], m.accounts["5100"], m.landed)
			}
			r := b.report()
			if r.RecoverableCents != m.accounts["1205"] || r.CollectedCents != m.accounts["2130"] || r.OtherCents != 0 {
				t.Errorf("seed %d %s: report %+v, accounts %v", seed, treatment, r, m.accounts)
			}
			return m
		}
		plain, claimed, inCost := run(domain.PurchaseTaxUnset), run(domain.PurchaseTaxRecoverable), run(domain.PurchaseTaxInCost)
		if fmt.Sprint(plain.accounts) != fmt.Sprint(inCost.accounts) || plain.shelf != inCost.shelf {
			t.Errorf("seed %d: tax in the cost changed the books:\n%v\n%v", seed, plain, inCost)
		}
		if claimed.accounts["1205"] != claimed.tax || claimed.tax == 0 {
			t.Errorf("seed %d: %d claimable in the books, %d on the bills", seed, claimed.accounts["1205"], claimed.tax)
		}
		// Without its tax, the claimed month is the plain one.
		claimed.accounts["1110"] += claimed.tax
		delete(claimed.accounts, "1205")
		if fmt.Sprint(plain.accounts) != fmt.Sprint(claimed.accounts) || plain.shelf != claimed.shelf {
			t.Errorf("seed %d: claimed tax reached stock, cost or profit:\n%v\n%v", seed, plain, claimed)
		}
	}
}

// A change applies to the next bill. Old ones keep their treatment, a page
// from before the change is refused, and a bill sent again is the same bill.
func TestPurchaseTaxSettingChanges(t *testing.T) {
	ctx := context.Background()
	b := newTaxBuyer(t, domain.PurchaseTaxUnset)
	p := b.poProduct(t, "TEA", 0, 0, 0)
	po := b.arrive(p, 40, 100)

	if _, err := b.bill(po, b.input("tax-unset", 1000, typedTax(100))); !errors.Is(err, ErrBillTaxChanged) {
		t.Errorf("tax on a bill of a business that records none: %v", err)
	}
	first, err := b.bill(po, b.input("first", 1000, nil))
	if err != nil {
		t.Fatal(err)
	}
	old := b.input("old-page", 1130, nil)
	b.choose(domain.PurchaseTaxRecoverable)
	if _, err := b.bill(po, old); !errors.Is(err, ErrBillTaxChanged) {
		t.Errorf("a page from before the change: %v", err)
	}
	// Sent before midnight, and again after it and after the setting moved.
	evening := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	in := b.input("second", 1130, typedTax(130))
	in.On, in.Now, in.InvoiceRef = time.Time{}, evening, "S-2"
	second, err := b.bill(po, in)
	if err != nil {
		t.Fatal(err)
	}
	before := b.count(t, `SELECT count(*) FROM accounting_lines WHERE workspace_id = $1`, b.ws.ID)
	b.choose(domain.PurchaseTaxInCost)
	in.Now = evening.AddDate(0, 0, 1)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			again, err := b.bill(po, in)
			if err != nil || !again.Duplicate || again.ID != second.ID || again.TaxCents == nil || *again.TaxCents != 130 ||
				again.TaxTreatment != domain.PurchaseTaxRecoverable || !again.BilledOn.Equal(second.BilledOn) {
				t.Errorf("sent again: %+v, %v", again, err)
			}
		}()
	}
	wg.Wait()
	if n := b.count(t, `SELECT count(*) FROM accounting_lines WHERE workspace_id = $1`, b.ws.ID); n != before {
		t.Errorf("sending again posted %d more lines", n-before)
	}
	if _, err := b.bill(po, b.input("third", 1130, typedTax(130))); err != nil {
		t.Fatal(err)
	}
	b.expect("one bill of each kind", map[string]int64{"1160": 3130, "1205": 130, "2100": 3260})
	bills, err := OrderBills(ctx, b.pool, b.ws.ID, po.ID)
	if err != nil || len(bills) != 3 {
		t.Fatal(bills, err)
	}
	for i, want := range []string{"unset", "recoverable", "in_cost"} {
		if bills[i].TaxTreatment != want || (bills[i].TaxCents == nil) != (i == 0) {
			t.Errorf("bill %d: %+v, want %s", i, bills[i], want)
		}
	}
	if bills[0].ID != first.ID {
		t.Error("bills out of order")
	}
	// 4,000 arrived; 1,000 + 1,000 + 1,130 of it is billed.
	if rec, err := ReconcilePurchaseOrder(ctx, b.pool, b.ws.ID, po.ID); err != nil || rec.UnbilledCents != 870 || rec.BilledTaxCents != 260 {
		t.Errorf("reconcile: %+v, %v", rec, err)
	}
	// Undoing the migration would lose this, so it refuses.
	files, _ := filepath.Glob("../../db/migrations/*_supplier_bill_tax.down.sql")
	if len(files) != 1 {
		t.Fatal("no down migration")
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.pool.Exec(ctx, string(sql)); err == nil || !strings.Contains(err.Error(), "Supplier bills have recorded tax") {
		t.Errorf("the down migration ran over recorded tax: %v", err)
	}
	// The release before this one writes a bill without the new columns.
	if _, err := b.pool.Exec(ctx, `INSERT INTO purchase_order_bills (workspace_id, po_id, supplier_id, bill_key, cents, billed_on, request_key)
		VALUES ($1, $2, $3, 'old-release', 100, CURRENT_DATE, 'old-release-request-key')`, b.ws.ID, po.ID, b.supplier.ID); err != nil {
		t.Errorf("the previous release can't record a bill: %v", err)
	}
}

func TestPurchaseTaxLimitsAndPermissions(t *testing.T) {
	ctx := context.Background()
	b := newTaxBuyer(t, domain.PurchaseTaxRecoverable)
	p := b.poProduct(t, "TEA", 0, 0, 0)
	po := b.arrive(p, 10, 100)
	for _, tax := range []int64{-1, 1131} {
		if _, err := b.bill(po, b.input("bad", 1130, typedTax(tax))); !errors.Is(err, ErrBillTax) {
			t.Errorf("tax %d of 1130: %v", tax, err)
		}
	}
	// Without its tax the whole 1,130 would be stock that never came.
	if _, err := b.bill(po, b.input("forgot", 1130, nil)); !errors.Is(err, ErrBillExceedsReceived) {
		t.Errorf("a bill whose tax was not entered: %v", err)
	}
	in := b.input("member", 1130, typedTax(130))
	if _, err := RecordSupplierBill(ctx, b.pool, b.ws.ID, po.ID, in, b.member(t, fmt.Sprintf("m-%d@example.test", time.Now().UnixNano()))); !errors.Is(err, ErrNotManager) {
		t.Errorf("a member records a bill: %v", err)
	}
	if _, err := RecordSupplierBill(ctx, b.pool, b.other.ID, po.ID, in, domain.User{ID: b.other.CreatedBy}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business bills this order: %v", err)
	}
	b.expect("nothing accepted yet", map[string]int64{})

	// Zero is an answer; a bill can also be tax alone, as at customs.
	if bill, err := b.bill(po, b.input("zero", 400, typedTax(0))); err != nil || bill.TaxCents == nil || *bill.TaxCents != 0 {
		t.Errorf("a bill with zero tax: %+v, %v", bill, err)
	}
	if bill, err := b.bill(po, b.input("customs", 52, typedTax(52))); err != nil || bill.AheadCents != 0 {
		t.Errorf("a bill that is all tax: %+v, %v", bill, err)
	}
	// Billed before it arrived: only the goods count as ahead.
	ahead := b.input("ahead", 1130, typedTax(130))
	ahead.AcceptAhead, ahead.AheadReason = true, "Paid in advance"
	if bill, err := b.bill(po, ahead); err != nil || bill.AheadCents != 400 {
		t.Errorf("a bill ahead of its goods: %+v, %v", bill, err)
	}
	b.expect("three bills", map[string]int64{"1160": 1400, "1205": 182, "2100": 1582})

	// Closed books take no bill, and no bill row is left behind.
	if err := accounting.CloseBooks(ctx, b.pool, int64(b.ws.ID), int64(b.actor.ID), b.today.AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	late := b.input("late", 100, typedTax(100))
	late.On = b.today.AddDate(0, 0, -1)
	if _, err := b.bill(po, late); !errors.Is(err, ErrBillPeriodClosed) {
		t.Errorf("a bill in a closed period: %v", err)
	}
	// An archived tax account is an error to show, never tax put in the cost.
	if err := accounting.ArchiveAccount(ctx, b.pool, int64(b.ws.ID), int64(b.actor.ID), b.accountID(t, b.ws.ID, "1205")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.bill(po, b.input("archived", 100, typedTax(100))); !errors.Is(err, ErrBillTaxAccount) {
		t.Errorf("the tax account is archived: %v", err)
	}
	if n := b.count(t, `SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1`, b.ws.ID); n != 3 {
		t.Errorf("%d bills, want 3", n)
	}
	other, err := NewReportRepository(b.repos).TaxOnBooks(ctx, b.other.ID, b.today, b.today)
	if err != nil || other != (accounting.TaxOnBooks{}) {
		t.Errorf("another business's report: %+v, %v", other, err)
	}
}

// A credit note gives back its tax, never more than the bill holds; paying
// and taking a payment back leave the tax alone.
func TestPurchaseTaxCreditsAndReversedPayment(t *testing.T) {
	ctx := context.Background()
	b := newTaxBuyer(t, domain.PurchaseTaxRecoverable)
	ws, owner := int64(b.ws.ID), int64(b.actor.ID)
	po := b.arrive(b.poProduct(t, "TEA", 0, 0, 0), 20, 100)
	bill, err := b.bill(po, b.input("bill", 1130, typedTax(130)))
	if err != nil {
		t.Fatal(err)
	}
	b.choose(domain.PurchaseTaxInCost)
	inCost, err := b.bill(po, b.input("in-cost", 565, typedTax(65)))
	if err != nil {
		t.Fatal(err)
	}
	inventory := b.accountID(t, b.ws.ID, "1160")
	credit := func(ref, key string, total, tax, account int64) (accounting.Posted, error) {
		return accounting.ApplyVendorCredit(ctx, b.pool, accounting.VendorCredit{WorkspaceID: ws, Ref: ref, Date: b.today, BillKey: key,
			Cents: total, TaxCents: tax, AccountID: account}, owner)
	}
	first, err := credit("CN-1", bill.BillKey, 339, 39, inventory)
	if err != nil {
		t.Fatal(err)
	}
	b.expect("three returned to the supplier", map[string]int64{"1160": 1265, "1205": 91, "2100": 1356})
	if again, err := credit("CN-1", bill.BillKey, 339, 39, inventory); err != nil || !again.Replayed || again.JournalID != first.JournalID {
		t.Errorf("credit sent again: %+v, %v", again, err)
	}
	if _, err := credit("CN-1", bill.BillKey, 339, 38, inventory); !errors.Is(err, accounting.ErrReplayConflict) {
		t.Errorf("the same credit with other tax: %v", err)
	}
	for name, tc := range map[string]struct {
		key        string
		total, tax int64
		account    int64
		want       error
	}{
		"more tax than is left":           {bill.BillKey, 200, 92, inventory, accounting.ErrCreditTax},
		"tax of a bill that kept it":      {inCost.BillKey, 113, 13, inventory, accounting.ErrCreditTax},
		"more tax than credit":            {bill.BillKey, 10, 11, inventory, accounting.ErrInvalidJournal},
		"negative tax":                    {bill.BillKey, 10, -1, inventory, accounting.ErrInvalidJournal},
		"goods sent into the tax account": {bill.BillKey, 200, 0, b.accountID(t, b.ws.ID, "1205"), accounting.ErrReceiptAccount},
	} {
		if _, err := credit("CN-bad", tc.key, tc.total, tc.tax, tc.account); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	checking := func() int64 {
		accounts, err := PayAccounts(ctx, b.pool, b.ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		return accounts[1].ID
	}()
	pay := accounting.VendorPayment{WorkspaceID: ws, Ref: "chk-1", Date: b.today, PaymentAccountID: checking,
		Bills: []accounting.BillAmount{{BillKey: bill.BillKey, Cents: 791}, {BillKey: inCost.BillKey, Cents: 565}}}
	if _, err := accounting.PayBills(ctx, b.pool, pay, owner); err != nil {
		t.Fatal(err)
	}
	b.expect("paid", map[string]int64{"1110": -1356, "1160": 1265, "1205": 91})
	if _, err := accounting.ReverseVendorPayment(ctx, b.pool, ws, "chk-1", b.today, owner); err != nil {
		t.Fatal(err)
	}
	b.expect("payment taken back", map[string]int64{"1160": 1265, "1205": 91, "2100": 1356})
	// The rest of the bill is credited: its tax and its goods are both gone.
	if _, err := credit("CN-2", bill.BillKey, 791, 91, inventory); err != nil {
		t.Fatal(err)
	}
	b.expect("the bill is undone", map[string]int64{"1160": 565, "2100": 565})
	if r := b.report(); r != (accounting.TaxOnBooks{}) {
		t.Errorf("report after the bill is undone: %+v", r)
	}
}

func TestBillGoodsAhead(t *testing.T) {
	tax := int64(100)
	b := POBill{Cents: 1100, TaxCents: &tax, TaxTreatment: "recoverable"}
	for _, tc := range []struct{ received, billed, want int64 }{
		{1000, 0, 0}, {1200, 500, 300}, {500, 700, 1000}, {0, 0, 1000},
	} {
		if got := b.aheadCents(tc.received, tc.billed); got != tc.want {
			t.Errorf("received %d billed %d: got %d want %d", tc.received, tc.billed, got, tc.want)
		}
	}
	b.TaxCents = nil
	if got := b.aheadCents(1000, 0); got != 100 {
		t.Errorf("no tax entered: %d", got)
	}
}
