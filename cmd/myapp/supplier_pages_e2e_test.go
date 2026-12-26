package main

// #1731: a page for each supplier, several contacts, kinds, search and pages.

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func TestSupplierPagesEndToEnd(t *testing.T) {
	b := newBooks(t, "e2e_supplier_pages") // one supplier, Hill Leaf, billed $18.00
	theirs := b.signIn(newAccount(t, b.ctx, b.pool, "other@supplier.test").User)
	post := func(br *browser, path string, form url.Values, want int) string {
		t.Helper()
		rec := br.do(http.MethodPost, path, form)
		if rec.Code != want {
			t.Fatalf("POST %s %v: %d %q, want %d\n%s", path, form, rec.Code, rec.Header().Get("Location"), want, snippet(rec.Body.String()))
		}
		if want == http.StatusSeeOther {
			return rec.Header().Get("Location")
		}
		return rec.Body.String()
	}
	has := func(body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Fatalf("page lacks %q:\n%s", w, snippet(body))
			}
		}
	}
	lacks := func(body string, not ...string) {
		t.Helper()
		for _, w := range not {
			if strings.Contains(body, w) {
				t.Fatalf("page shows %q:\n%s", w, snippet(body))
			}
		}
	}

	// Saved from the name alone, and taken to the new page.
	loc := post(b.owner, "/purchasing/suppliers", url.Values{"name": {"Valley Foods"}}, http.StatusSeeOther)
	m := regexp.MustCompile(`^(/purchasing/suppliers/(\d+))\?done=added$`).FindStringSubmatch(loc)
	if m == nil {
		t.Fatalf("after adding: %q", loc)
	}
	path, id := m[1], m[2]
	page := b.owner.page(loc)
	has(page, "Supplier added. Add the rest any time.", "Valley Foods", "Not added yet: a contact, phone, email", "Stock for sale", "Change details", "No purchase orders from this supplier yet")
	lacks(page, "This may be the same supplier")

	// Edit every field.
	save := url.Values{"action": {"save"}, "name": {"Valley Foods Inc"}, "kind": {"both"}, "contact": {"Ana Diaz"}, "phone": {"555-123-4567"},
		"email": {"orders@valley.test"}, "address": {"12 Market St"}, "website": {"www.valley.test"}, "accountNumber": {"VF-77"},
		"terms": {"Net 30"}, "leadDays": {"4"}, "notes": {"Delivers Mondays"}}
	if loc := post(b.owner, path, save, http.StatusSeeOther); loc != path+"?done=saved" {
		t.Fatalf("save: %q", loc)
	}
	page = b.owner.page(path)
	has(page, "Valley Foods Inc", "Stock and running costs", "tel:555-123-4567", "mailto:orders@valley.test", `href="https://www.valley.test"`, "VF-77", "Delivers Mondays", "12 Market St")
	lacks(page, "Not added yet")
	// A refused save keeps what was typed.
	bad := url.Values{"action": {"save"}, "name": {"Hill Leaf"}, "kind": {"inventory"}, "notes": {"typed but not saved"}}
	has(post(b.owner, path, bad, http.StatusConflict), "You already have a supplier with that name.", "typed but not saved")
	bad.Set("name", "Valley Foods Inc")
	bad.Set("leadDays", "soon")
	has(post(b.owner, path, bad, http.StatusBadRequest), "whole number of days", `value="soon"`)
	has(b.owner.page(path), "Delivers Mondays")

	// Three contacts; change one, remove one.
	tokenRe := regexp.MustCompile(`name="token" value="([0-9a-f]{32})"`)
	for _, name := range []string{"Sam Rep", "Kim Accounts", "Lee Driver"} {
		form := url.Values{"action": {"contact-add"}, "token": {tokenRe.FindStringSubmatch(b.owner.page(path))[1]}, "name": {name}, "role": {"Sales rep"}, "phone": {"555-000-0000"}}
		post(b.owner, path, form, http.StatusSeeOther)
		post(b.owner, path, form, http.StatusSeeOther) // sent twice, added once
	}
	has(b.owner.page(path), "Sam Rep", "Kim Accounts", "Lee Driver")
	if n := b.id(`SELECT count(*) FROM supplier_contacts WHERE supplier_id = $1`, id); n != 3 {
		t.Fatalf("%d contacts, want 3", n)
	}
	kim := itoa(b.id(`SELECT id FROM supplier_contacts WHERE name = 'Kim Accounts'`))
	lee := itoa(b.id(`SELECT id FROM supplier_contacts WHERE name = 'Lee Driver'`))
	post(b.owner, path, url.Values{"action": {"contact-save"}, "contactId": {kim}, "name": {"Kim Billing"}, "role": {"Accounts"}, "email": {"kim@valley.test"}}, http.StatusSeeOther)
	post(b.owner, path, url.Values{"action": {"contact-remove"}, "contactId": {lee}}, http.StatusSeeOther)
	page = b.owner.page(path)
	has(page, "Sam Rep", "Kim Billing", "Accounts", "mailto:kim@valley.test")
	lacks(page, "Kim Accounts", "Lee Driver")
	has(post(b.owner, path, url.Values{"action": {"contact-add"}, "token": {strings.Repeat("a", 32)}, "name": {" "}, "role": {"Driver"}}, http.StatusBadRequest), "Give the contact a name.")

	// A used form with other details is not reported as added, and keeps
	// what was typed.
	used := strings.Repeat("d", 32)
	first := url.Values{"action": {"contact-add"}, "token": {used}, "name": {"Noor Night"}}
	post(b.owner, path, first, http.StatusSeeOther)
	post(b.owner, path, first, http.StatusSeeOther)
	refused := post(b.owner, path, url.Values{"action": {"contact-add"}, "token": {used}, "name": {"Ola Other"}}, http.StatusBadRequest)
	has(refused, "This form expired. Please add the contact again.", `value="Ola Other"`)
	lacks(refused, "Contact added.")
	if n := b.id(`SELECT count(*) FROM supplier_contacts WHERE name IN ('Noor Night', 'Ola Other')`); n != 1 {
		t.Fatalf("%d contacts from one key, want 1", n)
	}
	// A refused change keeps what was typed, with its form open.
	has(post(b.owner, path, url.Values{"action": {"contact-save"}, "contactId": {kim}, "name": {""}, "role": {"Typed role"}}, http.StatusBadRequest),
		"Give the contact a name.", `value="Typed role"`, "<details open>")
	has(post(b.owner, "/purchasing/suppliers", url.Values{"name": {"Hill Leaf"}, "phone": {"555-999-8888"}}, http.StatusConflict),
		"You already have a supplier with that name.", `value="Hill Leaf"`, `value="555-999-8888"`)

	// A look-alike says so on both, and nothing is merged.
	twin := post(b.owner, "/purchasing/suppliers", url.Values{"name": {"valley foods, llc"}}, http.StatusSeeOther)
	has(b.owner.page(twin), "This may be the same supplier", "Valley Foods Inc", "Same or very close name")
	has(b.owner.page(path), "This may be the same supplier", "valley foods, llc")

	// The list: search by contact, filter, sort.
	has(b.owner.page("/purchasing/suppliers"), "3 suppliers", "Hill Leaf", "$18.00 owed", `href="`+path+`"`)
	found := b.owner.page("/purchasing/suppliers?q=kim+billing")
	has(found, "1 supplier", "Valley Foods Inc")
	lacks(found, "Hill Leaf")
	owed := b.owner.page("/purchasing/suppliers?owed=1&sort=owed")
	has(owed, "Hill Leaf", "1 supplier")
	lacks(owed, "Valley Foods")
	has(b.owner.page("/purchasing/suppliers?kind=non_inventory"), "Valley Foods Inc", "1 supplier")

	// The billed supplier's page shows its order and bill.
	hill := itoa(b.id(`SELECT id FROM suppliers WHERE workspace_id = $1 AND name = 'Hill Leaf'`, b.ws))
	has(b.owner.page("/purchasing/suppliers/"+hill), "PO-0001", "Invoice HL-77", "$18.00 owed", "$12.00", fmt.Sprintf(`href="/purchasing/orders/%d"`, b.purchase))
	has(b.owner.page("/purchasing"), `href="/purchasing/suppliers/`+hill+`"`, "All suppliers", "More details")

	// Archive and restore from the page.
	if loc := post(b.owner, path+"/archive", url.Values{"back": {"page"}}, http.StatusSeeOther); loc != path+"?done=archived" {
		t.Fatalf("archive: %q", loc)
	}
	has(b.owner.page(path), "Archived", "Restore supplier")
	lacks(b.owner.page("/purchasing/suppliers"), "Valley Foods Inc<")
	has(b.owner.page("/purchasing/suppliers?archived=1"), "Valley Foods Inc")
	post(b.owner, path, url.Values{"action": {"restore"}}, http.StatusSeeOther)
	has(b.owner.page(path), "Archive supplier")

	// A second business can neither read nor change any of it.
	snapshot := func() (s string) {
		t.Helper()
		if err := b.pool.QueryRow(b.ctx, `SELECT COALESCE((SELECT string_agg(s::text, ';' ORDER BY s.id) FROM suppliers s), '') ||
			COALESCE((SELECT string_agg(c::text, ';' ORDER BY c.id) FROM supplier_contacts c), '')`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()
	if rec := theirs.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business GET: %d", rec.Code)
	}
	sam := itoa(b.id(`SELECT id FROM supplier_contacts WHERE name = 'Sam Rep'`))
	changes := []url.Values{
		save, {"action": {"restore"}},
		{"action": {"contact-add"}, "token": {strings.Repeat("c", 32)}, "name": {"Mallory"}},
		{"action": {"contact-save"}, "contactId": {sam}, "name": {"Mallory"}},
		{"action": {"contact-remove"}, "contactId": {sam}},
	}
	for _, form := range changes {
		post(theirs, path, form, http.StatusNotFound)
	}
	post(theirs, path+"/archive", nil, http.StatusNotFound)
	if snapshot() != before {
		t.Error("another business's refused requests changed something")
	}
	// Naming their contact under one's own supplier changes nothing either.
	own := strings.TrimSuffix(post(theirs, "/purchasing/suppliers", url.Values{"name": {"Own"}}, http.StatusSeeOther), "?done=added")
	before = snapshot()
	post(theirs, own, url.Values{"action": {"contact-save"}, "contactId": {sam}, "name": {"Mallory"}}, http.StatusNotFound)
	post(theirs, own, url.Values{"action": {"contact-remove"}, "contactId": {sam}}, http.StatusSeeOther)
	lacks(theirs.page("/purchasing/suppliers"), "Valley", "Hill Leaf")
	lacks(theirs.page("/purchasing/suppliers?q=sam"), "Valley")

	// An accountant reads and is refused every change.
	for _, p := range []string{path, "/purchasing/suppliers", "/purchasing"} {
		page := b.accountant.page(p)
		has(page, "Valley Foods Inc")
		lacks(page, "Change details", "Add a contact", "Remove contact", "Archive supplier", `/archive"`, "Add supplier")
	}
	has(b.accountant.page(path), "Sam Rep", "VF-77")
	for _, form := range changes {
		post(b.accountant, path, form, http.StatusForbidden)
	}
	post(b.accountant, path+"/archive", nil, http.StatusForbidden)
	post(b.accountant, "/purchasing/suppliers", url.Values{"name": {"Theirs"}}, http.StatusForbidden)
	// A team member sees none of it.
	member := memberBrowser(t, b.app, b.pool, b.ws, domain.RoleMember)
	for _, p := range []string{path, "/purchasing/suppliers"} {
		if rec := member.do(http.MethodGet, p, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member GET %s: %d", p, rec.Code)
		}
	}
	if snapshot() != before {
		t.Error("a refused change changed something")
	}

	// The export carries the new fields and the contacts.
	rec := b.owner.do(http.MethodGet, "/data/export.zip", nil)
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("export: %d %v", rec.Code, err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		r, err := f.Open()
		b.must(err)
		data, err := io.ReadAll(r)
		b.must(err)
		r.Close()
		files[f.Name[strings.LastIndex(f.Name, "/")+1:]] = string(data)
	}
	has(files["suppliers.csv"], "kind", "address", "website", "account_number", "both", "12 Market St", "www.valley.test", "VF-77")
	has(files["supplier_contacts.csv"], "Sam Rep", "Kim Billing", "kim@valley.test")

	// Three hundred suppliers: ten on the purchasing page, pages on the list.
	b.exec(`INSERT INTO suppliers (workspace_id, name) SELECT $1, 'Vendor ' || lpad(n::text, 3, '0') FROM generate_series(1, 297) n`, b.ws)
	overview := b.owner.page("/purchasing")
	section := overview[strings.Index(overview, `<section class="pu-card" aria-labelledby="pu-suppliers"`):]
	if n := strings.Count(section, `class="pu-item" href="/purchasing/suppliers/`); n != 10 {
		t.Errorf("purchasing lists %d suppliers, want 10", n)
	}
	has(section, "Showing 10 of 300")
	list := b.owner.page("/purchasing/suppliers")
	has(list, "300 suppliers", "page 1 of 12", `href="/purchasing/suppliers?page=2"`)
	if n := strings.Count(list, `class="pu-item"`); n != 25 {
		t.Errorf("%d on a page, want 25", n)
	}
	has(b.owner.page("/purchasing/suppliers?q=vendor+2&page=2"), "Vendor 225", `href="/purchasing/suppliers?page=1&amp;q=vendor&#43;2"`)
}

// A bill settled by the supplier's credit left no money behind, so the page
// doesn't call it paid; and what an archived supplier is owed is still shown.
func TestSupplierPageCreditsAndArchivedOwed(t *testing.T) {
	b := newBooks(t, "e2e_supplier_credits") // Hill Leaf: 6 of 10 received, billed $18.00
	supplier := b.id(`SELECT id FROM suppliers WHERE workspace_id = $1`, b.ws)
	page := fmt.Sprintf("/purchasing/suppliers/%d", supplier)
	day := time.Now().In(config.Location())
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	key := func() (k string) {
		t.Helper()
		b.must(b.pool.QueryRow(b.ctx, `SELECT bill_key FROM purchase_order_bills WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, b.ws).Scan(&k))
		return k
	}
	inventory := int64(b.id(`SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1160'`, b.ws))
	credit := func(ref string, cents int64) {
		t.Helper()
		_, err := accounting.ApplyVendorCredit(b.ctx, b.pool, accounting.VendorCredit{WorkspaceID: int64(b.ws), Ref: ref, Date: day,
			BillKey: key(), Cents: cents, AccountID: inventory}, int64(b.acct.User.ID))
		b.must(err)
	}
	// shows checks the Bills section.
	shows := func(want ...string) {
		t.Helper()
		body := b.owner.page(page)
		body = body[strings.Index(body, `id="su-bills"`):strings.Index(body, "All suppliers")]
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Fatalf("bills lack %q:\n%s", w, body)
			}
		}
		if strings.Contains(body, "Paid") {
			t.Fatalf("a bill is called paid:\n%s", body)
		}
	}

	// $5.00 paid, then the other $13.00 credited.
	from, err := repository.PayAccounts(b.ctx, b.pool, b.ws)
	b.must(err)
	_, err = accounting.PayBills(b.ctx, b.pool, accounting.VendorPayment{WorkspaceID: int64(b.ws), Ref: "part-pay-1", Date: day,
		PaymentAccountID: from[0].ID,
		Bills:            []accounting.BillAmount{{BillKey: key(), Cents: 500}}}, int64(b.acct.User.ID))
	b.must(err)
	shows("$13.00 owed")

	// An archived supplier that is owed stays among those owed money.
	b.must(repository.ArchiveSupplier(b.ctx, b.pool, b.ws, int64(supplier), b.acct.User))
	owed := b.owner.page("/purchasing/suppliers?owed=1")
	for _, w := range []string{"Hill Leaf", "$13.00 owed", ">Archived</span>"} {
		if !strings.Contains(owed, w) {
			t.Fatalf("owed list lacks %q:\n%s", w, snippet(owed))
		}
	}
	credit("cm-1", 1300)
	shows("Invoice HL-77", "Nothing owed")
	if strings.Contains(b.owner.page("/purchasing/suppliers?owed=1"), "Hill Leaf") {
		t.Error("nothing is owed any more, yet still listed as owed")
	}
	b.must(repository.RestoreSupplier(b.ctx, b.pool, b.ws, int64(supplier), b.acct.User))

	// The rest arrives, is billed, and is credited in full.
	po, err := repository.GetPurchaseOrder(b.ctx, b.pool, b.ws, int64(b.purchase))
	b.must(err)
	_, err = repository.ReceivePurchaseOrder(b.ctx, b.pool, b.ws, po.ID, repository.POReceiveInput{Key: "credit-receive-key-01",
		Lines: []repository.POReceiveLine{{LineID: po.Lines[0].ID, Units: 4}}}, b.acct.User)
	b.must(err)
	_, err = repository.RecordSupplierBill(b.ctx, b.pool, b.ws, po.ID, repository.POBillInput{Cents: 1200, InvoiceRef: "HL-78", Key: "credit-bill-key-00001", On: day}, b.acct.User)
	b.must(err)
	shows("$12.00 owed")
	credit("cm-2", 1200)
	shows("Invoice HL-78", "Nothing owed")
}
