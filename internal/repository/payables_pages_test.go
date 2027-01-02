package repository

// #1732 on a real database: what is owed and how old it is, statements, one
// payment across bills and credits, each checked against accounts payable.
// Made-up shops only.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

type payer struct {
	poFixture
	t     *testing.T
	today time.Time
	n     int
}

func newPayer(t *testing.T, tag string) *payer {
	t.Helper()
	p := &payer{poFixture: newPOFixture(t, tag), t: t}
	day, err := businessDay(context.Background(), p.pool, p.ws.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	p.today = day
	return p
}

func (p *payer) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

// billFrom receives an order from s and records its bill, days ago.
func (p *payer) billFrom(s Supplier, cents int64, invoice string, days int) POBill {
	p.t.Helper()
	ctx := context.Background()
	p.n++
	prod := p.poProduct(p.t, fmt.Sprintf("PAY%d", p.n), 0, 0, 0)
	o, err := CreatePurchaseOrder(ctx, p.pool, p.ws.ID, PurchaseOrderInput{SupplierID: s.ID, Key: poKey("order"),
		Lines: []POLineInput{{ProductID: prod.ID, Units: 1, UnitCostCents: cents}}}, p.actor)
	p.must(err)
	o, err = ApprovePurchaseOrder(ctx, p.pool, p.ws.ID, o.ID, p.actor)
	p.must(err)
	_, err = p.receive(o, 1, poKey("arrive"), p.actor)
	p.must(err)
	b, err := RecordSupplierBill(ctx, p.pool, p.ws.ID, o.ID, POBillInput{Cents: cents, InvoiceRef: invoice, Key: poKey("bill"), On: p.today.AddDate(0, 0, -days)}, p.actor)
	p.must(err)
	return b
}

func (p *payer) account(code string) (id int64) {
	p.t.Helper()
	_, err := PayAccounts(context.Background(), p.pool, p.ws.ID)
	p.must(err)
	p.must(p.pool.QueryRow(context.Background(), `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = $2`, p.ws.ID, code).Scan(&id))
	return id
}

func (p *payer) payment(shares ...SupplierBillShare) SupplierPaymentInput {
	return SupplierPaymentInput{SupplierID: p.supplier.ID, Bills: shares, AccountID: p.account("1110"), Key: poKey("payment")}
}

func (p *payer) pay(in SupplierPaymentInput) (SupplierPayResult, error) {
	return PaySupplier(context.Background(), p.pool, p.ws.ID, in, p.actor)
}

func (p *payer) creditFor(b POBill, cents int64) SupplierCreditInput {
	return SupplierCreditInput{BillID: b.ID, Cents: cents, Reason: "price_correction", Number: "CN-9", Key: poKey("credit")}
}

func (p *payer) credit(in SupplierCreditInput) (SupplierPayResult, error) {
	return RecordSupplierCredit(context.Background(), p.pool, p.ws.ID, in, p.actor)
}

func (p *payer) journals() int {
	return p.count(p.t, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1`, p.ws.ID)
}

func (p *payer) report(asOf time.Time) PayablesReport {
	p.t.Helper()
	r, err := Payables(context.Background(), p.pool, p.ws.ID, asOf)
	p.must(err)
	var total int64
	var buckets PayablesBuckets
	for _, s := range r.Suppliers {
		var owed int64
		for _, b := range s.Bills {
			owed += b.OpenCents
		}
		if owed != s.Total {
			p.t.Errorf("%s: bills add up to %d, total %d", s.Name, owed, s.Total)
		}
		total += owed
		for i, c := range s.Buckets {
			buckets[i] += c
		}
	}
	if total != r.Total || buckets != r.Buckets || buckets[0]+buckets[1]+buckets[2]+buckets[3] != total {
		p.t.Errorf("totals disagree: %d and %v, report %d and %v", total, buckets, r.Total, r.Buckets)
	}
	return r
}

// agrees checks, on every one of the last days, that the bills add up to
// accounts payable and each supplier's statement closes on what is owed to
// it, and that the statement can start on any of them.
func (p *payer) agrees(when string, days int, suppliers ...Supplier) {
	p.t.Helper()
	for d := days; d >= 0; d-- {
		on := p.today.AddDate(0, 0, -d)
		r := p.report(on)
		if r.Total != r.BooksCents {
			p.t.Errorf("%s, %d days ago: bills %d, accounts payable %d", when, d, r.Total, r.BooksCents)
		}
		for _, s := range suppliers {
			var owed int64
			for _, row := range r.Suppliers {
				if row.ID == s.ID {
					owed = row.Total
				}
			}
			st, err := SupplierStatement(context.Background(), p.pool, p.ws.ID, s.ID, on.AddDate(0, 0, -7), on)
			p.must(err)
			if st.Closing != owed || st.Opening+st.Billed+st.Reversed-st.Paid-st.Credited != st.Closing {
				p.t.Errorf("%s, %s %d days ago: statement %+v, owed %d", when, s.Name, d, st, owed)
			}
			balance := st.Opening
			for _, l := range st.Lines {
				if balance += l.Cents; balance != l.Balance {
					p.t.Errorf("%s: running balance %d, want %d", when, l.Balance, balance)
				}
			}
		}
	}
}

// Acceptance of #580: $600 of a $1,000 bill leaves $400; a $50 credit
// leaves $350; nothing beyond what is owed; each form once.
func TestPayPartOfABillThenCreditIt(t *testing.T) {
	p := newPayer(t, "payables")
	b := p.billFrom(p.supplier, 100000, "INV-1", 40)
	owed := func(want int64, what string) {
		t.Helper()
		if r := p.report(p.today); r.Total != want || r.BooksCents != want || (want > 0 && r.Buckets != PayablesBuckets{0, want, 0, 0}) {
			t.Fatalf("%s: %+v, want %d owed", what, r, want)
		}
	}
	owed(100000, "billed")

	in := p.payment(SupplierBillShare{b.ID, 60000})
	res, err := p.pay(in)
	if err != nil || res.Duplicate {
		t.Fatalf("pay: %+v, %v", res, err)
	}
	owed(40000, "after $600")
	if again, err := p.pay(in); err != nil || !again.Duplicate || again.JournalID != res.JournalID {
		t.Fatalf("the same form again: %+v, %v", again, err)
	}
	owed(40000, "the same form again")
	other := in
	other.Bills = []SupplierBillShare{{b.ID, 100}}
	if _, err := p.pay(other); !errors.Is(err, ErrPayKeyUsed) {
		t.Fatalf("the form's key for another amount: %v", err)
	}

	c := p.creditFor(b, 5000)
	c.Note = "  agreed   by phone "
	credited, err := p.credit(c)
	if err != nil || credited.Duplicate {
		t.Fatalf("credit: %+v, %v", credited, err)
	}
	owed(35000, "after a $50 credit")
	c.Note = "another note"
	if again, err := p.credit(c); err != nil || !again.Duplicate || again.JournalID != credited.JournalID {
		t.Fatalf("the same credit again: %+v, %v", again, err)
	}
	c.Cents = 100
	if _, err := p.credit(c); !errors.Is(err, ErrCreditKeyUsed) {
		t.Fatalf("the credit's key for another amount: %v", err)
	}
	owed(35000, "the same credit again")
	for code, want := range map[string]int64{"1110": -60000, "1160": 100000, "2100": 35000, "5200": 5000} {
		if got := p.codeBalance(t, p.ws.ID, code); got != want {
			t.Errorf("account %s: %d, want %d", code, got, want)
		}
	}

	n := p.journals()
	if _, err := p.pay(p.payment(SupplierBillShare{b.ID, 35001})); !errors.Is(err, ErrPayMoreThanOwed) {
		t.Errorf("a cent too much: %v", err)
	}
	if _, err := p.credit(p.creditFor(b, 35001)); !errors.Is(err, ErrCreditOverOwed) {
		t.Errorf("a credit a cent too large: %v", err)
	}
	if p.journals() != n {
		t.Error("a refused payment or credit was recorded")
	}
	owed(35000, "after refusals")

	st, err := SupplierStatement(context.Background(), p.pool, p.ws.ID, p.supplier.ID, p.today.AddDate(0, 0, -10), p.today)
	p.must(err)
	if st.Opening != 100000 || st.Closing != 35000 || st.Paid != 60000 || st.Credited != 5000 || len(st.Lines) != 2 {
		t.Fatalf("statement: %+v", st)
	}
	if l := st.Lines[0]; l.Kind != SupplierLinePayment || l.Detail != "Checking" || l.Balance != 40000 || fmt.Sprint(l.Bills) != "[invoice INV-1]" {
		t.Errorf("payment line: %+v", l)
	}
	if l := st.Lines[1]; l.Detail != "Vendor credit: price correction, credit note CN-9. agreed by phone" || l.Balance != 35000 {
		t.Errorf("credit line: %+v", l)
	}
	p.agrees("paid and credited", 41, p.supplier)
}

// One payment across bills is one entry; one share too large refuses all of
// it. Ages, earlier dates and a reversal.
func TestOnePaymentAcrossBills(t *testing.T) {
	p := newPayer(t, "payacross")
	ctx := context.Background()
	second, err := CreateSupplier(ctx, p.pool, p.ws.ID, SupplierInput{Name: "aardvark Foods"}, p.actor)
	p.must(err)
	var bills []POBill
	for i, days := range []int{91, 90, 61, 60, 31, 30, 0} {
		bills = append(bills, p.billFrom(p.supplier, int64(1000*(i+1)), fmt.Sprintf("A-%d", days), days))
	}
	theirs := p.billFrom(second, 700, "", 5)
	r := p.report(p.today)
	if want := (PayablesBuckets{6000 + 7000 + 700, 4000 + 5000, 2000 + 3000, 1000}); r.Buckets != want || r.Total != 28700 {
		t.Fatalf("ages: %v, want %v", r.Buckets, want)
	}
	if len(r.Suppliers) != 2 || r.Suppliers[0].Name != "aardvark Foods" || r.Suppliers[0].Bills[0].POLabel == "" {
		t.Fatalf("suppliers: %+v", r.Suppliers)
	}

	n := p.journals()
	for name, tc := range map[string]struct {
		shares []SupplierBillShare
		want   error
	}{
		"one share too large":     {[]SupplierBillShare{{bills[0].ID, 1000}, {bills[1].ID, 2001}}, ErrPayMoreThanOwed},
		"another supplier's bill": {[]SupplierBillShare{{bills[0].ID, 1000}, {theirs.ID, 700}}, ErrBillNotSuppliers},
		"a bill twice":            {[]SupplierBillShare{{bills[0].ID, 500}, {bills[0].ID, 500}}, ErrBillNotSuppliers},
		"no bills":                {nil, ErrPayNoBills},
		"nothing on a bill":       {[]SupplierBillShare{{bills[0].ID, 0}}, ErrPayAmount},
		"too many bills":          {make([]SupplierBillShare, maxPayBills+1), ErrPayTooManyBills},
	} {
		if _, err := p.pay(p.payment(tc.shares...)); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	wrong := p.payment(SupplierBillShare{bills[0].ID, 1000})
	wrong.AccountID = p.account("1160")
	if _, err := p.pay(wrong); !errors.Is(err, ErrPayAccount) {
		t.Errorf("paid from inventory: %v", err)
	}
	wrong = p.payment(SupplierBillShare{bills[0].ID, 1000})
	wrong.Key = "short"
	if _, err := p.pay(wrong); !errors.Is(err, ErrPOKey) {
		t.Errorf("no form key: %v", err)
	}
	if p.journals() != n || p.report(p.today).Total != 28700 {
		t.Fatal("a refused payment was recorded")
	}

	// The same form sent five times at once pays once.
	in := p.payment(SupplierBillShare{bills[0].ID, 1000}, SupplierBillShare{bills[1].ID, 500})
	var wg sync.WaitGroup
	results := make([]SupplierPayResult, 5)
	errs := make([]error, 5)
	for i := range results {
		wg.Add(1)
		go func() { defer wg.Done(); results[i], errs[i] = p.pay(in) }()
	}
	wg.Wait()
	fresh := 0
	for i := range results {
		p.must(errs[i])
		if !results[i].Duplicate {
			fresh++
		}
	}
	if fresh != 1 || p.journals() != n+1 {
		t.Fatalf("%d of five were new, %d journals", fresh, p.journals()-n)
	}
	if got := p.codeBalance(t, p.ws.ID, "1110"); got != -1500 {
		t.Errorf("checking %d, want -1500", got)
	}
	if r = p.report(p.today); r.Total != 27200 || r.Buckets[3] != 0 || r.Buckets[2] != 4500 {
		t.Errorf("after paying: %+v", r)
	}
	if was := p.report(p.today.AddDate(0, 0, -1)); was.Total != 21700 || was.BooksCents != was.Total {
		t.Errorf("the day before the payment and the last bill: %d, books %d", was.Total, was.BooksCents)
	}
	p.agrees("paid", 95, p.supplier, second)

	// The cheque bounces: each bill owes again.
	_, err = accounting.ReverseVendorPayment(ctx, p.pool, int64(p.ws.ID), "po-pay-"+in.Key, p.today, int64(p.actor.ID))
	p.must(err)
	st, err := SupplierStatement(ctx, p.pool, p.ws.ID, p.supplier.ID, p.today, p.today)
	p.must(err)
	if last := st.Lines[len(st.Lines)-1]; st.Reversed != 1500 || st.Closing != 28000 || last.Kind != SupplierLineReversal || len(last.Bills) != 2 {
		t.Errorf("statement after the reversal: %+v", st)
	}
	p.agrees("reversed", 3, p.supplier, second)
}

// An entry made straight into accounts payable, and a bill with no purchase
// order behind it, are shown for what they are.
func TestPayablesSayWhenTheBooksDiffer(t *testing.T) {
	p := newPayer(t, "paydiffer")
	ctx := context.Background()
	p.billFrom(p.supplier, 10000, "INV-1", 3)
	_, err := accounting.PostReceipt(ctx, p.pool, accounting.Receipt{WorkspaceID: int64(p.ws.ID), Key: "loose-1", Date: p.today.AddDate(0, 0, -2),
		Vendor: "Acme Wholesale", TotalCents: 2500, Splits: []accounting.Split{{AccountID: p.account("1160"), Cents: 2500}}}, int64(p.actor.ID))
	p.must(err)
	r := p.report(p.today)
	last := r.Suppliers[len(r.Suppliers)-1]
	if len(r.Suppliers) != 2 || last.ID != 0 || last.Name != "" || last.Total != 2500 || last.Bills[0].Description != "Receipt, Acme Wholesale" {
		t.Fatalf("a bill with no supplier on record: %+v", r.Suppliers)
	}
	if r.Total != 12500 || r.BooksCents != 12500 {
		t.Fatalf("total %d, books %d", r.Total, r.BooksCents)
	}
	_, err = accounting.PostEntry(ctx, p.pool, accounting.Journal{WorkspaceID: int64(p.ws.ID), Date: p.today, SourceKey: "direct-1", Description: "Typed in",
		Lines: []accounting.Line{{AccountID: p.account("1160"), DebitCents: 4000}, {AccountID: p.account("2100"), CreditCents: 4000}}, PostedBy: int64(p.actor.ID)})
	p.must(err)
	if r = p.report(p.today); r.Total != 12500 || r.BooksCents != 16500 {
		t.Errorf("after a direct entry: total %d, books %d", r.Total, r.BooksCents)
	}
	if r = p.report(p.today.AddDate(0, 0, -1)); r.Total != 12500 || r.BooksCents != 12500 {
		t.Errorf("the day before it: total %d, books %d", r.Total, r.BooksCents)
	}
}

// Another business, a team member and an accountant are refused, and a
// closed period takes nothing.
func TestPayablesRefusals(t *testing.T) {
	p := newPayer(t, "payrefuse")
	ctx := context.Background()
	b := p.billFrom(p.supplier, 10000, "INV-1", 3)
	n := p.journals()
	stranger := domain.User{ID: p.other.CreatedBy}
	accounts, err := PayAccounts(ctx, p.pool, p.other.ID)
	p.must(err)
	in := p.payment(SupplierBillShare{b.ID, 1000})
	in.AccountID = accounts[0].ID
	if _, err := PaySupplier(ctx, p.pool, p.other.ID, in, stranger); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business paying: %v", err)
	}
	// Even naming a supplier of its own.
	own, err := CreateSupplier(ctx, p.pool, p.other.ID, SupplierInput{Name: "Own"}, stranger)
	p.must(err)
	in.SupplierID = own.ID
	if _, err := PaySupplier(ctx, p.pool, p.other.ID, in, stranger); !errors.Is(err, ErrBillNotSuppliers) {
		t.Errorf("another business paying as its own supplier: %v", err)
	}
	if _, err := RecordSupplierCredit(ctx, p.pool, p.other.ID, p.creditFor(b, 1000), stranger); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business crediting: %v", err)
	}
	if _, err := SupplierStatement(ctx, p.pool, p.other.ID, p.supplier.ID, p.today, p.today); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business's statement: %v", err)
	}
	if r, err := Payables(ctx, p.pool, p.other.ID, p.today); err != nil || r.Total != 0 || r.BooksCents != 0 || len(r.Suppliers) != 0 {
		t.Errorf("another business sees %+v, %v", r, err)
	}
	// This business paying from the other's account.
	in = p.payment(SupplierBillShare{b.ID, 1000})
	in.AccountID = accounts[0].ID
	if _, err := p.pay(in); !errors.Is(err, ErrPayAccount) {
		t.Errorf("paid from another business's account: %v", err)
	}

	staff := p.member(t, fmt.Sprintf("pay-staff-%d@example.test", time.Now().UnixNano()))
	for _, role := range []string{domain.RoleMember, domain.RoleAccountant} {
		_, err := p.pool.Exec(ctx, `UPDATE workspace_members SET role = $3 WHERE workspace_id = $1 AND user_id = $2`, p.ws.ID, staff.ID, role)
		p.must(err)
		if _, err := PaySupplier(ctx, p.pool, p.ws.ID, p.payment(SupplierBillShare{b.ID, 1000}), staff); !errors.Is(err, ErrNotManager) {
			t.Errorf("%s paying: %v", role, err)
		}
		if _, err := RecordSupplierCredit(ctx, p.pool, p.ws.ID, p.creditFor(b, 1000), staff); !errors.Is(err, ErrNotManager) {
			t.Errorf("%s crediting: %v", role, err)
		}
	}
	for name, tc := range map[string]struct {
		change func(*SupplierCreditInput)
		want   error
	}{
		"goods sent back": {func(c *SupplierCreditInput) { c.Reason = "return" }, ErrCreditReason},
		"no number":       {func(c *SupplierCreditInput) { c.Number = "  " }, ErrCreditNumber},
		"long note":       {func(c *SupplierCreditInput) { c.Note = strings.Repeat("n", 201) }, ErrCreditText},
		"nothing":         {func(c *SupplierCreditInput) { c.Cents = 0 }, ErrCreditAmount},
		"tax over it":     {func(c *SupplierCreditInput) { c.TaxCents = typedTax(1001) }, ErrCreditTaxAmount},
		"tax not claimed": {func(c *SupplierCreditInput) { c.TaxCents = typedTax(100) }, ErrCreditTaxAmount},
	} {
		c := p.creditFor(b, 1000)
		tc.change(&c)
		if _, err := p.credit(c); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if p.count(t, `SELECT count(*) FROM accounting_accounts WHERE workspace_id = $1 AND code = '5200'`, p.ws.ID) != 0 {
		t.Error("a refused credit opened the purchase discounts account")
	}

	// Purchase discounts archived: said plainly, nothing recorded.
	if _, err := p.credit(p.creditFor(b, 100)); err != nil {
		t.Fatal(err)
	}
	n++
	p.must(accounting.ArchiveAccount(ctx, p.pool, int64(p.ws.ID), int64(p.actor.ID), p.account("5200")))
	if _, err := p.credit(p.creditFor(b, 100)); !errors.Is(err, ErrCreditAccount) {
		t.Errorf("purchase discounts archived: %v", err)
	}
	_, err = p.pool.Exec(ctx, `UPDATE accounting_accounts SET active = true, archived_at = NULL WHERE workspace_id = $1 AND code = '5200'`, p.ws.ID)
	p.must(err)

	p.must(accounting.CloseBooks(ctx, p.pool, int64(p.ws.ID), int64(p.actor.ID), p.today))
	if _, err := p.pay(p.payment(SupplierBillShare{b.ID, 1000})); !errors.Is(err, ErrPayPeriodClosed) {
		t.Errorf("paying in a closed period: %v", err)
	}
	if _, err := p.credit(p.creditFor(b, 1000)); !errors.Is(err, ErrPayPeriodClosed) {
		t.Errorf("a credit in a closed period: %v", err)
	}
	if p.journals() != n || p.report(p.today).Total != 9900 {
		t.Errorf("%d journals, want %d; %d owed", p.journals(), n, p.report(p.today).Total)
	}
}

// A form sent again after midnight is the same payment or credit (#1354).
func TestPayablesFormsAfterMidnight(t *testing.T) {
	p := newPayer(t, "paymidnight")
	setZone(t, p.posFixture, "America/Los_Angeles")
	p.today = newYearsEve.AddDate(0, 0, -1).Truncate(24 * time.Hour)
	b := p.billFrom(p.supplier, 10000, "INV-1", 3)
	in, c := p.payment(SupplierBillShare{b.ID, 1000}), p.creditFor(b, 500)
	for i, at := range []time.Time{newYearsEve, newYearsEve.Add(12 * time.Hour)} {
		in.Now, c.Now = at, at
		paid, err := p.pay(in)
		p.must(err)
		credited, err := p.credit(c)
		p.must(err)
		if paid.Duplicate != (i == 1) || credited.Duplicate != (i == 1) {
			t.Errorf("try %d: payment %+v, credit %+v", i, paid, credited)
		}
	}
	if n := p.count(t, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1 AND entry_date = '2025-12-31'`, p.ws.ID); n != 2 {
		t.Errorf("%d entries dated New Year's Eve, want 2", n)
	}
}

// A credit on a bill whose tax was claimed back says how much of it is tax,
// and gives that part back; no more than the bill still holds.
func TestCreditOnABillWithClaimedTax(t *testing.T) {
	b := newTaxBuyer(t, domain.PurchaseTaxRecoverable)
	ctx := context.Background()
	po := b.arrive(b.poProduct(t, "TAXED", 0, 0, 0), 10, 10000)
	bill, err := b.bill(po, b.input("bill", 113000, typedTax(13000)))
	if err != nil {
		t.Fatal(err)
	}
	day, err := businessDay(ctx, b.pool, b.ws.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if day.Before(b.today) { // the fixture dates its bill in UTC
		day = b.today
	}
	held := func() int64 {
		t.Helper()
		r, err := Payables(ctx, b.pool, b.ws.ID, day)
		if err != nil || r.Total != r.BooksCents {
			t.Fatalf("%+v, %v", r, err)
		}
		return r.Suppliers[0].Bills[0].TaxHeldCents
	}
	if held() != 13000 {
		t.Fatalf("tax held %d", held())
	}
	in := SupplierCreditInput{BillID: bill.ID, Cents: 11300, Reason: "allowance", Number: "CN-1", Key: poKey("credit"), Now: day.Add(20 * time.Hour)}
	credit := func(tax *int64) error {
		in.TaxCents = tax
		_, err := RecordSupplierCredit(ctx, b.pool, b.ws.ID, in, b.actor)
		return err
	}
	if err := credit(nil); !errors.Is(err, ErrCreditTaxMissing) {
		t.Fatalf("tax not given: %v", err)
	}
	if err := credit(typedTax(1300)); err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]int64{"1160": 100000, "1205": 11700, "2100": 101700, "5200": 10000} {
		if got := b.codeBalance(t, b.ws.ID, code); got != want {
			t.Errorf("account %s: %d, want %d", code, got, want)
		}
	}
	if held() != 11700 {
		t.Errorf("tax held after the credit: %d", held())
	}
	in.Key, in.Cents = poKey("credit"), 20000
	if err := credit(typedTax(11701)); !errors.Is(err, ErrCreditTaxAmount) {
		t.Errorf("more tax than the bill holds: %v", err)
	}
	if err := credit(typedTax(0)); err != nil {
		t.Errorf("a credit note with no tax: %v", err)
	}
}

func TestFutureBillRefusals(t *testing.T) {
	p := newPayer(t, "futurebill")
	b := p.billFrom(p.supplier, 10000, "INV-F", 1)
	in, c := p.payment(SupplierBillShare{b.ID, 1000}), p.creditFor(b, 1000)
	in.Now = p.today.AddDate(0, 0, -4)
	c.Now = in.Now
	n := p.journals()
	if _, err := p.pay(in); !errors.Is(err, ErrBeforeBill) {
		t.Errorf("early payment: %v", err)
	}
	if _, err := p.credit(c); !errors.Is(err, ErrBeforeBill) {
		t.Errorf("early credit: %v", err)
	}
	if p.journals() != n {
		t.Error("refusal changed journals")
	}
}
