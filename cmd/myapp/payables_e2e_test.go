package main

// #1732: what a shop owes its suppliers, through the app's own routes on
// Postgres: the aging page and its CSV, one payment across two bills, a
// credit, the statement, and who is refused. Made-up shops only.

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// supplierBill delivers one unit at cents from a supplier and records its
// bill, dated on.
func supplierBill(t *testing.T, ctx context.Context, pool *pgxpool.Pool, acct domain.Account, supplier, cents int64, invoice string, on time.Time) int64 {
	t.Helper()
	ws, by, stamp := acct.Workspace.ID, acct.User, strconv.FormatInt(time.Now().UnixNano(), 10)
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "S" + stamp, Name: "Case of cola", Price: 2000})
	ok(err)
	o, err := repository.CreatePurchaseOrder(ctx, pool, ws, repository.PurchaseOrderInput{SupplierID: supplier, Key: "order-key-" + stamp,
		Lines: []repository.POLineInput{{ProductID: p.ID, Units: 1, UnitCostCents: cents}}}, by)
	ok(err)
	o, err = repository.ApprovePurchaseOrder(ctx, pool, ws, o.ID, by)
	ok(err)
	_, err = repository.ReceivePurchaseOrder(ctx, pool, ws, o.ID, repository.POReceiveInput{Key: "receive-key-" + stamp,
		Lines: []repository.POReceiveLine{{LineID: o.Lines[0].ID, Units: 1}}}, by)
	ok(err)
	b, err := repository.RecordSupplierBill(ctx, pool, ws, o.ID, repository.POBillInput{Cents: cents, InvoiceRef: invoice, Key: "bill-key-" + stamp, On: on}, by)
	ok(err)
	return b.ID
}

func TestPayablesEndToEnd(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_payables")
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ok(db.Migrate(ctx, pool))
	accounts := repository.NewAccountRepository(repository.New(pool))
	a := newAccount(t, ctx, pool, "payables-a@example.test")
	b := newAccount(t, ctx, pool, "payables-b@example.test")
	ws := a.Workspace.ID
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	browse := func(u domain.User, n string) *browser {
		t.Helper()
		tok := strings.Repeat("y", 42) + n
		ok(accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)))
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}
	}
	join := func(role, n string) *browser {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, "payables-"+role+"@example.test")
		ok(err)
		_, err = pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role)
		ok(err)
		return browse(u, n)
	}
	owner, other := browse(a.User, "A"), browse(b.User, "B")
	member, admin, accountant := join(domain.RoleMember, "M"), join(domain.RoleAdmin, "D"), join(domain.RoleAccountant, "C")

	const page = "/purchasing/payables"
	if body := owner.page(page); !strings.Contains(body, "Nothing was owed on supplier bills") {
		t.Fatalf("empty page:\n%s", snippet(body))
	}
	s, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: "Hill Beverage"}, a.User)
	ok(err)
	today := config.BusinessDate(time.Now(), config.Location())
	first := supplierBill(t, ctx, pool, a, s.ID, 100000, "HB-1", today.AddDate(0, 0, -45))
	second := supplierBill(t, ctx, pool, a, s.ID, 20000, "HB-2", today.AddDate(0, 0, -5))
	var checking int64
	if _, err := repository.PayAccounts(ctx, pool, ws); err != nil {
		t.Fatal(err)
	}
	ok(pool.QueryRow(ctx, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1110'`, ws).Scan(&checking))
	statement := fmt.Sprintf("/purchasing/suppliers/%d/statement", s.ID)

	has := func(what, body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing %q\n%s", what, w, snippet(body))
			}
		}
	}
	journals := func() (n int) {
		t.Helper()
		ok(pool.QueryRow(ctx, `SELECT count(*) FROM accounting_journals`).Scan(&n))
		return n
	}
	token := func(form, body string) string {
		t.Helper()
		m := regexp.MustCompile(`(?s)` + form + `.*?name="token" value="([0-9a-f]{32})"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no form %s with a token", form)
		}
		return m[1]
	}
	payForm := func(shares ...string) url.Values {
		t.Helper()
		f := url.Values{"token": {token(fmt.Sprintf(`id="pay-%d"`, s.ID), owner.page(page))}, "supplier": {fmt.Sprint(s.ID)}, "account": {fmt.Sprint(checking)}}
		for i := 0; i < len(shares); i += 2 {
			f.Add("bill", shares[i])
			f.Set("amount-"+shares[i], shares[i+1])
		}
		return f
	}
	creditForm := func(amount string) url.Values {
		t.Helper()
		return url.Values{"token": {token(`action="/purchasing/payables/credit"`, owner.page(page))}, "bill": {fmt.Sprint(first)},
			"amount": {amount}, "reason": {"allowance"}, "number": {"CN-1"}}
	}
	post := func(br *browser, path string, form url.Values, code int, want string) {
		t.Helper()
		rec := br.do(http.MethodPost, path, form)
		got := rec.Header().Get("Location")
		if code != http.StatusSeeOther {
			got = rec.Body.String()
		}
		if rec.Code != code || !strings.Contains(strings.ReplaceAll(got, "&#39;", "'"), want) {
			t.Fatalf("POST %s: %d, want %d and %q\n%s", path, rec.Code, code, want, snippet(got))
		}
	}
	one, two := fmt.Sprint(first), fmt.Sprint(second)

	has("aging", owner.page(page), "$1,200.00", "Invoice HB-1", "45 days old", "31 to 60 days", "This agrees with accounts payable", "Record payment for ticked bills", "returned or damaged goods")

	// Refused, with nothing recorded and what was typed kept.
	n := journals()
	post(owner, page+"/pay", payForm(one, "1000.00", two, "200.01"), http.StatusConflict, "more than is still owed on its bill, so nothing was recorded")
	post(owner, page+"/pay", payForm(one, "abc"), http.StatusBadRequest, `value="abc"`)
	post(owner, page+"/pay", payForm(), http.StatusBadRequest, "Tick the bills")
	noAccount := payForm(one, "10.00")
	noAccount.Del("account")
	post(owner, page+"/pay", noAccount, http.StatusBadRequest, "Choose the account you paid from")
	noToken := payForm(one, "10.00")
	noToken.Del("token")
	post(owner, page+"/pay", noToken, http.StatusBadRequest, "This form expired")
	post(owner, page+"/credit", creditForm("1000.01"), http.StatusConflict, "more than is still owed on the bill")
	noReason := creditForm("10.00")
	noReason.Del("reason")
	post(owner, page+"/credit", noReason, http.StatusBadRequest, "Choose why the supplier gave the credit")

	// Another business, a team member and an accountant can't record.
	for name, br := range map[string]*browser{"accountant": accountant, "member": member} {
		for path, form := range map[string]url.Values{page + "/pay": payForm(one, "10.00"), page + "/credit": creditForm("10.00")} {
			if rec := br.do(http.MethodPost, path, form); rec.Code != http.StatusForbidden {
				t.Errorf("%s POST %s: %d", name, path, rec.Code)
			}
		}
	}
	post(other, page+"/pay", payForm(one, "10.00"), http.StatusNotFound, "")
	post(other, page+"/credit", creditForm("10.00"), http.StatusNotFound, "")
	if rec := other.do(http.MethodGet, statement, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business's statement: %d", rec.Code)
	}
	if body := other.page(page) + other.page(page+".csv"); strings.Contains(body, "Hill Beverage") || strings.Contains(body, "HB-1") {
		t.Error("another business sees the bills")
	}
	for _, p := range []string{page, page + ".csv", statement} {
		if rec := member.do(http.MethodGet, p, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member GET %s: %d", p, rec.Code)
		}
	}
	if journals() != n {
		t.Fatal("a refused request was recorded")
	}

	// $600 on one bill and all $200 of the other, in one entry, once.
	paid := payForm(one, "600.00", two, "200.00")
	post(owner, page+"/pay", paid, http.StatusSeeOther, page+"?done=paid")
	post(owner, page+"/pay", paid, http.StatusSeeOther, page+"?done=paidDup")
	paid.Set("amount-"+one, "1.00")
	post(owner, page+"/pay", paid, http.StatusConflict, "already recorded a different payment")
	if journals() != n+1 {
		t.Fatalf("one payment made %d entries", journals()-n)
	}
	body := owner.page(page + "?done=paid")
	has("after paying", body, "Payment recorded", "$400.00", "$600.00 settled", "This agrees with accounts payable")
	if strings.Contains(body, "HB-2") {
		t.Error("a bill paid in full is still listed")
	}
	// An admin records the $50 credit: $350 owed.
	credit := creditForm("50.00")
	post(admin, page+"/credit", credit, http.StatusSeeOther, page+"?done=credited")
	post(admin, page+"/credit", credit, http.StatusSeeOther, page+"?done=creditedDup")
	has("after the credit", owner.page(page), "$350.00", "This agrees with accounts payable")

	// Yesterday it was all still owed, and nothing can be recorded there.
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	body = owner.page(page + "?asOf=" + yesterday)
	has("yesterday", body, "$1,200.00", "44 days old", "This agrees with accounts payable", "Go to today")
	if strings.Contains(body, `method="post" action="/purchasing`) {
		t.Error("an earlier date offers a form")
	}
	for _, q := range []string{"?asOf=soon", "?asOf=2999-01-01"} {
		if rec := owner.do(http.MethodGet, page+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}

	// An accountant reads the same figures and is offered no form.
	body = accountant.page(page)
	has("accountant", body, "$350.00", "Hill Beverage")
	if strings.Contains(body, `method="post" action="/purchasing`) || strings.Contains(body, `name="bill"`) {
		t.Error("an accountant is offered a form")
	}
	rows, err := csv.NewReader(strings.NewReader(accountant.page(page + ".csv"))).ReadAll()
	ok(err)
	got := map[string]string{}
	for _, r := range rows[1:] {
		got[r[0]] = r[14]
	}
	if want := map[string]string{"Bill": "350.00", "Supplier total": "350.00", "Total": "350.00", "Accounts payable in the books": "350.00", "Difference": "0.00"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("CSV: %v", rows)
	}
	body = accountant.page(statement)
	has("statement", body, "Balance brought forward", "Bill, invoice HB-1", "Payment from Checking", "For invoice HB-1, invoice HB-2", "allowance, credit note CN-1", "Closing balance", "$350.00", "@media print")
	has("statement from today", owner.page(statement+"?from="+today.Format(time.DateOnly)), "$1,200.00", "$350.00")
	if rec := owner.do(http.MethodGet, statement+"?from="+today.Format(time.DateOnly)+"&to="+yesterday, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("dates the wrong way round: %d", rec.Code)
	}

	// An entry made straight into accounts payable is pointed out.
	var inventory, payable int64
	ok(pool.QueryRow(ctx, `SELECT (SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1160'), (SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '2100')`, ws).Scan(&inventory, &payable))
	_, err = accounting.PostEntry(ctx, pool, accounting.Journal{WorkspaceID: int64(ws), Date: today, SourceKey: "direct-1", Description: "Typed in",
		Lines: []accounting.Line{{AccountID: inventory, DebitCents: 4000}, {AccountID: payable, CreditCents: 4000}}, PostedBy: int64(a.User.ID)})
	ok(err)
	has("a difference", owner.page(page), "Accounts payable in your books is $390.00 on the same date, $40.00 more than these bills add up to")

	ok(accounting.CloseBooks(ctx, pool, int64(ws), int64(a.User.ID), today))
	n = journals()
	post(owner, page+"/pay", payForm(one, "10.00"), http.StatusConflict, "Your books are closed for today's date, so the payment can't be recorded")
	post(owner, page+"/credit", creditForm("10.00"), http.StatusConflict, "Your books are closed for today's date, so the credit can't be recorded")
	if journals() != n {
		t.Error("a closed period took an entry")
	}
}

// A bill whose VAT was claimed back asks how much of a credit is VAT, in the
// business's own money.
func TestPayablesCreditWithTax(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_payables_tax", "NP", "NPR")
	saveSettings(b, "purchase_tax", "recoverable", "registration", "registered", "rate", "13")
	order, _ := taxOrder(t, ctx, pool, acct, 10000)
	rec := b.do(http.MethodPost, order, url.Values{"action": {"bill"}, "token": {strings.Repeat("k", 32)}, "treatment": {"recoverable"}, "amount": {"1130.00"}, "tax": {"130.00"}, "invoice": {"PW-7"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("bill: %d %s", rec.Code, snippet(rec.Body.String()))
	}
	const page = "/purchasing/payables"
	body := b.page(page)
	for _, want := range []string{"VAT in that credit", "You claimed Rs 130.00 back on this bill", "Rs 1,130.00"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\n%s", want, snippet(body))
		}
	}
	bill := regexp.MustCompile(`name="bill" value="(\d+)"`).FindStringSubmatch(body)[1]
	form := url.Values{"token": {strings.Repeat("c", 32)}, "bill": {bill}, "amount": {"113.00"}, "reason": {"discount"}, "number": {"CN-2"}}
	if rec := b.do(http.MethodPost, page+"/credit", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Enter the VAT in the credit") {
		t.Errorf("VAT not given: %d", rec.Code)
	}
	form.Set("tax", "13.00")
	if rec := b.do(http.MethodPost, page+"/credit", form); rec.Header().Get("Location") != page+"?done=credited" {
		t.Fatalf("credit: %d %s", rec.Code, snippet(rec.Body.String()))
	}
	if body = b.page(page); !strings.Contains(body, "Rs 1,017.00") || !strings.Contains(body, "You claimed Rs 117.00 back") || !strings.Contains(body, "This agrees") {
		t.Errorf("after the credit:\n%s", snippet(body))
	}
}
