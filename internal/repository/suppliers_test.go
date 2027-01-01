package repository

// #1731: supplier profiles, contacts, the searchable list and the balances
// of many suppliers at once, against a real database. Skipped without
// TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// countingReader counts the queries made through it.
type countingReader struct {
	poReader
	n int
}

func (c *countingReader) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.n++
	return c.poReader.Query(ctx, sql, args...)
}

func (c *countingReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.n++
	return c.poReader.QueryRow(ctx, sql, args...)
}

func (f poFixture) addSupplier(t *testing.T, in SupplierInput) Supplier {
	t.Helper()
	s, err := CreateSupplier(context.Background(), f.pool, f.ws.ID, in, f.actor)
	if err != nil {
		t.Fatalf("add %q: %v", in.Name, err)
	}
	return s
}

func TestSupplierProfileUpdateRestoreAndTenancy(t *testing.T) {
	f := newPOFixture(t, "supprofile")
	ctx := context.Background()
	ws, id := f.ws.ID, f.supplier.ID
	intruder := domain.User{ID: f.other.CreatedBy}

	s, err := GetSupplier(ctx, f.pool, ws, id)
	if err != nil || s.Kind != SupplierKindInventory {
		t.Fatalf("a new supplier = %+v, %v; want stock for sale", s, err)
	}
	in := SupplierInput{Name: "  Acme   Wholesale Ltd ", Kind: SupplierKindBoth, ContactName: "Ana", Email: "ana@acme.test", Phone: "555-123-4567",
		Address: "12  Market St", Website: "www.acme.test", AccountNumber: "A-1001", Terms: "Net 15", LeadTimeDays: 3, Notes: "Line one\r\nline two"}
	if err := UpdateSupplier(ctx, f.pool, ws, id, in, f.actor); err != nil {
		t.Fatal(err)
	}
	s, err = GetSupplier(ctx, f.pool, ws, id)
	if err != nil || s.Name != "Acme Wholesale Ltd" || s.Kind != SupplierKindBoth || s.Address != "12 Market St" || s.Website != "www.acme.test" ||
		s.AccountNumber != "A-1001" || s.LeadTimeDays != 3 || s.Notes != "Line one\nline two" {
		t.Fatalf("after update = %+v, %v", s, err)
	}
	for name, c := range map[string]struct {
		change func(*SupplierInput)
		want   error
	}{
		"no name":      {func(i *SupplierInput) { i.Name = " " }, ErrSupplierName},
		"long address": {func(i *SupplierInput) { i.Address = strings.Repeat("a", 301) }, ErrSupplierText},
		"long website": {func(i *SupplierInput) { i.Website = strings.Repeat("a", 201) }, ErrSupplierText},
		"long account": {func(i *SupplierInput) { i.AccountNumber = strings.Repeat("1", 81) }, ErrSupplierText},
		"odd kind":     {func(i *SupplierInput) { i.Kind = "services" }, ErrSupplierKind},
		"lead time":    {func(i *SupplierInput) { i.LeadTimeDays = 366 }, ErrSupplierText},
	} {
		bad := in
		c.change(&bad)
		if err := UpdateSupplier(ctx, f.pool, ws, id, bad, f.actor); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	other := f.addSupplier(t, SupplierInput{Name: "Beta Foods"})
	if err := UpdateSupplier(ctx, f.pool, ws, other.ID, SupplierInput{Name: "acme wholesale ltd"}, f.actor); !errors.Is(err, ErrSupplierExists) {
		t.Errorf("renaming onto a current name: %v", err)
	}
	member := f.member(t, fmt.Sprintf("member-%d@example.test", time.Now().UnixNano()))
	if err := UpdateSupplier(ctx, f.pool, ws, id, in, member); !errors.Is(err, ErrNotManager) {
		t.Errorf("a member updated: %v", err)
	}
	if err := RestoreSupplier(ctx, f.pool, ws, id, member); !errors.Is(err, ErrNotManager) {
		t.Errorf("a member restored: %v", err)
	}

	// Archive, take the name, then restore.
	if err := ArchiveSupplier(ctx, f.pool, ws, id, f.actor); err != nil {
		t.Fatal(err)
	}
	taken := f.addSupplier(t, SupplierInput{Name: "Acme Wholesale Ltd"})
	if err := RestoreSupplier(ctx, f.pool, ws, id, f.actor); !errors.Is(err, ErrSupplierExists) {
		t.Fatalf("restoring over a taken name: %v", err)
	}
	if err := ArchiveSupplier(ctx, f.pool, ws, taken.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSupplier(ctx, f.pool, ws, id, f.actor); err != nil {
		t.Fatal(err)
	}
	if s, _ := GetSupplier(ctx, f.pool, ws, id); s.Archived {
		t.Error("still archived after restore")
	}

	// Another business reads and changes nothing.
	contact := SupplierContactInput{Name: "Ana", Role: "Sales rep"}
	if err := AddSupplierContact(ctx, f.pool, ws, id, contact, poKey("contact"), f.actor); err != nil {
		t.Fatal(err)
	}
	contacts, err := SupplierContacts(ctx, f.pool, ws, id)
	if err != nil || len(contacts) != 1 {
		t.Fatalf("contacts = %+v, %v", contacts, err)
	}
	theirs := f.other.ID
	if _, err := GetSupplier(ctx, f.pool, theirs, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business read it: %v", err)
	}
	for name, err := range map[string]error{
		"update":         UpdateSupplier(ctx, f.pool, theirs, id, SupplierInput{Name: "Taken over"}, intruder),
		"restore":        RestoreSupplier(ctx, f.pool, theirs, id, intruder),
		"add contact":    AddSupplierContact(ctx, f.pool, theirs, id, contact, poKey("contact"), intruder),
		"change contact": UpdateSupplierContact(ctx, f.pool, theirs, id, contacts[0].ID, SupplierContactInput{Name: "Mallory"}, intruder),
		"remove contact": RemoveSupplierContact(ctx, f.pool, theirs, id, contacts[0].ID, intruder),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("another business, %s: %v, want not found", name, err)
		}
	}
	// Nor with their own user naming this business.
	if err := UpdateSupplier(ctx, f.pool, ws, id, SupplierInput{Name: "Taken over"}, intruder); !errors.Is(err, ErrNotManager) {
		t.Errorf("an outsider updated: %v", err)
	}
	if got, _ := SupplierContacts(ctx, f.pool, theirs, id); len(got) != 0 {
		t.Errorf("another business listed %d contacts", len(got))
	}
	if list, err := SearchSuppliers(ctx, f.pool, theirs, SupplierFilter{Search: "Acme"}); err != nil || list.Total != 0 {
		t.Errorf("another business found %d, %v", list.Total, err)
	}
	if b, err := SupplierBalancesFor(ctx, f.pool, theirs, []int64{id}); err != nil || b[id] != (SupplierBalance{}) {
		t.Errorf("another business's balance = %+v, %v", b[id], err)
	}
	after, _ := SupplierContacts(ctx, f.pool, ws, id)
	if s, _ := GetSupplier(ctx, f.pool, ws, id); s.Name != "Acme Wholesale Ltd" || len(after) != 1 || after[0].Name != "Ana" {
		t.Fatalf("changed by another business: %+v %+v", s, after)
	}
}

func TestSupplierContacts(t *testing.T) {
	f := newPOFixture(t, "supcontacts")
	ctx := context.Background()
	ws, id := f.ws.ID, f.supplier.ID
	list := func() []SupplierContact {
		t.Helper()
		c, err := SupplierContacts(ctx, f.pool, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, name := range []string{"Ana", "Ben", "Cam"} {
		key := poKey("c-" + name)
		// The same form sent twice adds one.
		for range 2 {
			if err := AddSupplierContact(ctx, f.pool, ws, id, SupplierContactInput{Name: name, Role: "Driver", Email: name + "@acme.test"}, key, f.actor); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := list()
	if len(got) != 3 || got[0].Name != "Ana" || got[2].Name != "Cam" {
		t.Fatalf("contacts = %+v", got)
	}
	// An identical resend is quiet; the same key with anything else is
	// refused, on this supplier or another.
	used := poKey("used")
	dee := SupplierContactInput{Name: "Dee", Role: "Driver"}
	other := f.addSupplier(t, SupplierInput{Name: "Beta Foods"})
	for range 2 {
		if err := AddSupplierContact(ctx, f.pool, ws, id, dee, used, f.actor); err != nil {
			t.Fatal(err)
		}
	}
	if err := AddSupplierContact(ctx, f.pool, ws, id, SupplierContactInput{Name: "Eve", Role: "Driver"}, used, f.actor); !errors.Is(err, ErrPOKey) {
		t.Errorf("other details with a used key: %v", err)
	}
	if err := AddSupplierContact(ctx, f.pool, ws, other.ID, dee, used, f.actor); !errors.Is(err, ErrPOKey) {
		t.Errorf("another supplier with a used key: %v", err)
	}
	if got = list(); len(got) != 4 || got[3].Name != "Dee" {
		t.Fatalf("after the used key = %+v", got)
	}
	if err := RemoveSupplierContact(ctx, f.pool, ws, id, got[3].ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if err := UpdateSupplierContact(ctx, f.pool, ws, id, got[1].ID, SupplierContactInput{Name: "Benedict", Role: "Accounts", Phone: "555-000-1111", Notes: "Mornings"}, f.actor); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := RemoveSupplierContact(ctx, f.pool, ws, id, got[0].ID, f.actor); err != nil {
			t.Fatal(err)
		}
	}
	got = list()
	if len(got) != 2 || got[0].Name != "Benedict" || got[0].Role != "Accounts" || got[0].Email != "" || got[0].Notes != "Mornings" {
		t.Fatalf("after change and remove = %+v", got)
	}
	for want, in := range map[error]SupplierContactInput{
		ErrContactName: {Name: " "},
		ErrContactText: {Name: "Dee", Role: strings.Repeat("r", 61)},
	} {
		if err := AddSupplierContact(ctx, f.pool, ws, id, in, poKey("bad"), f.actor); !errors.Is(err, want) {
			t.Errorf("%+v: %v, want %v", in, err, want)
		}
	}
	if err := AddSupplierContact(ctx, f.pool, ws, id, SupplierContactInput{Name: "Dee"}, "short", f.actor); !errors.Is(err, ErrPOKey) {
		t.Errorf("no form key: %v", err)
	}
	member := f.member(t, fmt.Sprintf("member-%d@example.test", time.Now().UnixNano()))
	if err := RemoveSupplierContact(ctx, f.pool, ws, id, got[0].ID, member); !errors.Is(err, ErrNotManager) || len(list()) != 2 {
		t.Errorf("a member removed a contact: %v", err)
	}
}

// The set-based balances are the ones SupplierBalanceFor gives one at a
// time: orders in every state, part receipts at a changed cost, bills, part
// payments and a reversed one, vendor credits, a bill ahead of its delivery,
// tax claimed back and an archived supplier.
func TestSupplierBalancesForEqualsOneAtATime(t *testing.T) {
	f := newPOFixture(t, "supbalances")
	ctx := context.Background()
	ws := f.ws.ID
	p := f.poProduct(t, "BAL", 0, 0, 2.00)
	suppliers := []Supplier{f.supplier}
	for i := range 5 {
		suppliers = append(suppliers, f.addSupplier(t, SupplierInput{Name: fmt.Sprintf("Balance %d", i)}))
	}
	on := func(s Supplier) poFixture { g := f; g.supplier = s; return g }
	bill := func(o PurchaseOrder, cents int64, ahead bool) POBill {
		t.Helper()
		in := POBillInput{Cents: cents, Key: poKey("bill"), AcceptAhead: ahead}
		if ahead {
			in.AheadReason = "Paid before delivery"
		}
		b, err := RecordSupplierBill(ctx, f.pool, ws, o.ID, in, f.actor)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	accounts, err := PayAccounts(ctx, f.pool, ws)
	if err != nil {
		t.Fatal(err)
	}
	pay := func(o PurchaseOrder, b POBill, cents int64) (ref string) {
		t.Helper()
		key := poKey("pay")
		if _, err := PaySupplierBill(ctx, f.pool, ws, o.ID, SupplierPayInput{BillID: b.ID, Cents: cents, AccountID: accounts[0].ID, Key: key}, f.actor); err != nil {
			t.Fatal(err)
		}
		return "po-pay-" + key
	}
	credit := func(b POBill, cents int64) {
		t.Helper()
		if _, err := accounting.ApplyVendorCredit(ctx, f.pool, accounting.VendorCredit{WorkspaceID: int64(ws), Ref: poKey("credit"), Date: b.BilledOn,
			BillKey: b.BillKey, Cents: cents, AccountID: f.accountID(t, ws, accounting.CodeInventory)}, int64(f.actor.ID)); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(o PurchaseOrder, units int) {
		t.Helper()
		if _, err := f.receive(o, units, poKey("recv"), f.actor); err != nil {
			t.Fatal(err)
		}
	}

	// 0: part received, billed, part paid; a second order still on order.
	o := on(suppliers[0]).order(t, p, 10, 300)
	receive(o, 6)
	pay(o, bill(o, 1800, false), 500)
	on(suppliers[0]).order(t, p, 4, 250)
	// 1: received and paid in full, then a cancelled order.
	o = on(suppliers[1]).order(t, p, 5, 200)
	receive(o, 5)
	pay(o, bill(o, 1000, false), 1000)
	o = on(suppliers[1]).order(t, p, 3, 999)
	if _, err := CancelPurchaseOrder(ctx, f.pool, ws, o.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	// 2: billed before anything arrived; received but not billed.
	o = on(suppliers[2]).order(t, p, 8, 150)
	bill(o, 700, true)
	o = on(suppliers[2]).order(t, p, 2, 125)
	receive(o, 1)
	// 3: tax claimed back on the bill.
	if _, err := f.pool.Exec(ctx, `INSERT INTO business_finance_settings (workspace_id, purchase_tax) VALUES ($1, $2)`, ws, domain.PurchaseTaxRecoverable); err != nil {
		t.Fatal(err)
	}
	o = on(suppliers[3]).order(t, p, 10, 100)
	receive(o, 10)
	tax := int64(130)
	if _, err := RecordSupplierBill(ctx, f.pool, ws, o.ID, POBillInput{Cents: 1130, TaxCents: &tax, TaxTreatment: domain.PurchaseTaxRecoverable, Key: poKey("bill")}, f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM business_finance_settings WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	// 4: a payment reversed, then partly credited.
	o = on(suppliers[4]).order(t, p, 6, 100)
	receive(o, 6)
	b4 := bill(o, 600, false)
	ref := pay(o, b4, 400)
	paidOn, found, err := accounting.PaymentDate(ctx, f.pool, int64(ws), ref)
	if err != nil || !found {
		t.Fatalf("payment date: %v %v", found, err)
	}
	if _, err := accounting.ReverseVendorPayment(ctx, f.pool, int64(ws), ref, paidOn, int64(f.actor.ID)); err != nil {
		t.Fatal(err)
	}
	credit(b4, 150)
	// 0 is credited as well, and 2 is archived while owed.
	first, err := SupplierBills(ctx, f.pool, ws, suppliers[0].ID)
	if err != nil || len(first) != 1 {
		t.Fatalf("bills = %+v, %v", first, err)
	}
	var b0 POBill
	if err := f.pool.QueryRow(ctx, `SELECT bill_key, billed_on FROM purchase_order_bills WHERE workspace_id = $1 AND supplier_id = $2`,
		ws, suppliers[0].ID).Scan(&b0.BillKey, &b0.BilledOn); err != nil {
		t.Fatal(err)
	}
	credit(b0, 200)
	if err := ArchiveSupplier(ctx, f.pool, ws, suppliers[2].ID, f.actor); err != nil {
		t.Fatal(err)
	}
	// 5: nothing at all.

	var ids []int64
	for _, s := range suppliers {
		ids = append(ids, s.ID)
	}
	q := &countingReader{poReader: f.pool}
	got, err := SupplierBalancesFor(ctx, q, ws, ids)
	if err != nil {
		t.Fatal(err)
	}
	many := q.n
	owed := 0
	for i, s := range suppliers {
		want, err := SupplierBalanceFor(ctx, f.pool, ws, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got[s.ID] != want {
			t.Errorf("supplier %d: %+v, one at a time %+v", i, got[s.ID], want)
		}
		if want.OwedCents > 0 {
			owed++
		}
		if i < 5 && want == (SupplierBalance{}) {
			t.Errorf("supplier %d has no balance to compare", i)
		}
	}
	// 1800 - 500 paid - 200 credited, and 600 with its payment reversed less 150.
	if owed != 4 || got[suppliers[0].ID].OwedCents != 1100 || got[suppliers[4].ID].OwedCents != 450 {
		t.Errorf("%d suppliers are owed, %d and %d; want 4, 1100 and 450", owed, got[suppliers[0].ID].OwedCents, got[suppliers[4].ID].OwedCents)
	}
	q.n = 0
	if _, err := SupplierBalancesFor(ctx, q, ws, ids[:1]); err != nil || q.n != many {
		t.Errorf("one supplier took %d queries, six took %d (%v)", q.n, many, err)
	}

	// The bills of a supplier add up to what is owed, and its orders to what
	// was ordered.
	bills, err := SupplierBills(ctx, f.pool, ws, suppliers[0].ID)
	if err != nil || len(bills) != 1 || bills[0].OwedCents != got[suppliers[0].ID].OwedCents {
		t.Errorf("bills = %+v, %v", bills, err)
	}
	orders, err := SupplierOrders(ctx, f.pool, ws, suppliers[0].ID, 10)
	if err != nil || len(orders) != 2 || orders[0].OrderedCents != 1000 || orders[0].Outstanding != 4 || orders[1].Outstanding != 4 {
		t.Errorf("orders = %+v, %v", orders, err)
	}

	// Sorted and filtered by what is owed.
	list, err := SearchSuppliers(ctx, f.pool, ws, SupplierFilter{Owed: true, ByOwed: true})
	if err != nil || list.Total != 4 {
		t.Fatalf("owed = %+v, %v", list, err)
	}
	for i := 1; i < len(list.Rows); i++ {
		if list.Rows[i-1].Balance.OwedCents < list.Rows[i].Balance.OwedCents {
			t.Errorf("not most owed first: %+v", list.Rows)
		}
	}
	// The archived one is listed, marked as archived; asking for archived
	// ones alone gives only it.
	archived := 0
	for _, r := range list.Rows {
		if r.Archived {
			archived++
		}
	}
	if only, err := SearchSuppliers(ctx, f.pool, ws, SupplierFilter{Owed: true, Archived: true}); err != nil || archived != 1 || only.Total != 1 || only.Rows[0].ID != suppliers[2].ID {
		t.Errorf("archived and owed: %d among all, alone %+v, %v", archived, only, err)
	}
}

func TestSearchSuppliersAndPages(t *testing.T) {
	f := newPOFixture(t, "supsearch") // one supplier: Acme Wholesale
	ctx := context.Background()
	ws := f.ws.ID
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO suppliers (workspace_id, name, kind, phone, email, contact_name)
		SELECT $1, 'Vendor ' || lpad(n::text, 3, '0'), CASE n % 3 WHEN 0 THEN 'inventory' WHEN 1 THEN 'non_inventory' ELSE 'both' END,
		       '(555) 010-' || lpad(n::text, 4, '0'), 'orders' || n || '@vendor.test', CASE WHEN n = 42 THEN 'Priya Shah' ELSE '' END
		FROM generate_series(1, 299) n`, ws); err != nil {
		t.Fatal(err)
	}
	search := func(f_ SupplierFilter) (SupplierList, int) {
		t.Helper()
		q := &countingReader{poReader: f.pool}
		list, err := SearchSuppliers(ctx, q, ws, f_)
		if err != nil {
			t.Fatal(err)
		}
		return list, q.n
	}
	first, n := search(SupplierFilter{})
	if first.Total != 300 || first.Pages != 12 || first.Page != 1 || len(first.Rows) != SupplierPageSize || first.Rows[0].Name != "Acme Wholesale" || first.Rows[1].Name != "Vendor 001" {
		t.Fatalf("first page = total %d pages %d %q", first.Total, first.Pages, first.Rows[0].Name)
	}
	last, m := search(SupplierFilter{Page: 99})
	if last.Page != 12 || len(last.Rows) != 25 || last.Rows[24].Name != "Vendor 299" {
		t.Fatalf("last page = %d, %d rows", last.Page, len(last.Rows))
	}
	_, one := search(SupplierFilter{Search: "Vendor 007"})
	if n != m || n != one || n > 4 {
		t.Errorf("queries: %d, %d and %d; want the same small number", n, m, one)
	}
	seen := map[int64]bool{}
	for p := 1; p <= 12; p++ {
		l, _ := search(SupplierFilter{Page: p})
		for _, r := range l.Rows {
			seen[r.ID] = true
		}
	}
	if len(seen) != 300 {
		t.Errorf("the pages hold %d suppliers, want 300", len(seen))
	}
	kate := f.addSupplier(t, SupplierInput{Name: "Zed Supply"})
	if err := AddSupplierContact(ctx, f.pool, ws, kate.ID, SupplierContactInput{Name: "Kateryna Ilves"}, poKey("kate"), f.actor); err != nil {
		t.Fatal(err)
	}
	for term, want := range map[string]string{
		"vendor 123": "Vendor 123", "priya": "Vendor 042", "010-0077": "Vendor 077", "5550100077": "Vendor 077",
		"orders205@": "Vendor 205", "kateryna": "Zed Supply", "acme": "Acme Wholesale",
	} {
		l, _ := search(SupplierFilter{Search: term})
		if l.Total != 1 || l.Rows[0].Name != want {
			t.Errorf("search %q: %d found, want %s", term, l.Total, want)
		}
	}
	for _, term := range []string{"%", "_", `\`, "nobody at all", "\x00zz"} {
		if l, _ := search(SupplierFilter{Search: term}); l.Total != 0 || l.Page != 1 || l.Pages != 1 {
			t.Errorf("search %q found %d", term, l.Total)
		}
	}
	// Stock and running costs each include those that are both.
	for kind, want := range map[string]int{SupplierKindInventory: 99 + 100 + 2, SupplierKindNonInventory: 200, SupplierKindBoth: 100, "": 301} {
		if l, _ := search(SupplierFilter{Kind: kind}); l.Total != want {
			t.Errorf("kind %q: %d, want %d", kind, l.Total, want)
		}
	}
	if err := ArchiveSupplier(ctx, f.pool, ws, kate.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if l, _ := search(SupplierFilter{Archived: true}); l.Total != 1 || l.Rows[0].Name != "Zed Supply" {
		t.Errorf("archived = %d", l.Total)
	}
	if l, _ := search(SupplierFilter{}); l.Total != 300 {
		t.Errorf("current = %d", l.Total)
	}
	if l, _ := search(SupplierFilter{Owed: true}); l.Total != 0 {
		t.Errorf("owed = %d, want none", l.Total)
	}
}

func TestPossibleSupplierDuplicates(t *testing.T) {
	f := newPOFixture(t, "supdup")
	ctx := context.Background()
	ws := f.ws.ID
	a := f.addSupplier(t, SupplierInput{Name: "Garland Beverage, Inc.", Phone: "(555) 123-4567", Email: "Orders@Garland.test"})
	f.addSupplier(t, SupplierInput{Name: "garland  beverage L.L.C."})
	f.addSupplier(t, SupplierInput{Name: "GB Distribution", Phone: "+1 555.123.4567"})
	f.addSupplier(t, SupplierInput{Name: "Another name", Email: "orders@garland.test"})
	f.addSupplier(t, SupplierInput{Name: "Garland Bakery", Phone: "555"})
	gone := f.addSupplier(t, SupplierInput{Name: "Garland Beverage Co"})
	if err := ArchiveSupplier(ctx, f.pool, ws, gone.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	got, err := PossibleSupplierDuplicates(ctx, f.pool, ws, a)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, d := range got {
		found[d.Supplier.Name] = strings.Join(d.Same, "+")
	}
	want := map[string]string{"garland beverage L.L.C.": "name", "GB Distribution": "phone", "Another name": "email"}
	if fmt.Sprint(found) != fmt.Sprint(want) {
		t.Errorf("duplicates = %v, want %v", found, want)
	}
	// A typed name is not a duplicate of the supplier of that very name, only
	// of the others like it.
	typed, err := PossibleSupplierDuplicates(ctx, f.pool, ws, Supplier{Name: "  GARLAND   Beverage, inc. "})
	if err != nil || len(typed) != 1 || typed[0].Supplier.Name != "garland beverage L.L.C." {
		t.Errorf("the typed name's duplicates = %v, %v", typed, err)
	}
	// Words that only look like suffixes stay, and a name is never emptied.
	for in, want := range map[string]string{"Co": "co", "Company Co.": "company", "Inc Magazine Ltd": "inc magazine", "Smith & Co., Ltd": "smith"} {
		if got := supplierNameKey(in); got != want {
			t.Errorf("key of %q = %q, want %q", in, got, want)
		}
	}
	// Another business's look-alikes are never shown.
	theirs := a
	theirs.ID = 0
	if got, err := PossibleSupplierDuplicates(ctx, f.pool, f.other.ID, theirs); err != nil || len(got) != 0 {
		t.Errorf("another business sees %d, %v", len(got), err)
	}
}
