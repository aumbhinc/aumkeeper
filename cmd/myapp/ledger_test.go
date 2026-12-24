package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestLedgerWithoutDB(t *testing.T) {
	h := handlers.NewLedgerHandler(render.NewRenderer(loadTemplates(t), false), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ledger", nil))
	if !strings.Contains(rec.Body.String(), "ledger is unavailable") {
		t.Error("ledger page should explain it is unavailable without a DB")
	}
	for _, path := range []string{"/ledger", "/ledger/1/delete"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("POST %s without DB: want 503, got %d", path, rec.Code)
		}
	}
}

func TestLedgerTemplateRendersData(t *testing.T) {
	rec := httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "ledger", &render.RenderData{
		Errors: map[string]string{"amount": "Enter an amount such as 120.50."},
		Ledger: render.LedgerView{
			From: "2026-12-01", To: "2026-12-06", Label: "Dec 1, 2026 – Dec 6, 2026", CSVURL: "/ledger?format=csv",
			Income: 25, Expenses: 1200, Net: -1175,
			ExpenseByCategory: []render.RankRow{{Name: "Rent", Amount: 1200, Pct: 100}},
			Entries: []render.LedgerRow{
				{ID: 0, Date: "Dec 5, 2026", Kind: "income", Category: "Sales", Description: "Payment for INV-0001 · Acme", Amount: 25, InvoiceID: 3, InvoiceCode: "INV-0001"},
				{ID: 7, Date: "Dec 1, 2026", Kind: "expense", Category: "Rent", Amount: 1200},
			},
			Form:              render.LedgerForm{Kind: "income", Amount: "12,x"},
			ExpenseCategories: []string{"Rent"}, IncomeCategories: []string{"Sales"},
		},
	})
	body := rec.Body.String()
	for _, want := range []string{"−$1,175.00", `href="/invoices?id=3"`, "from invoice", `action="/ledger/7/delete"`, "−$1,200.00",
		"Enter an amount such as 120.50.", `value="12,x"`, `value="income" selected`, `list="cat-income"`, "Export CSV"} {
		if !strings.Contains(body, want) {
			t.Errorf("ledger page missing %q", want)
		}
	}
}

// End-to-end: add, bad input, CSV, delete, workspace isolation.
func TestLedgerFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_ledger")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewLedgerService(repository.NewLedgerRepository(repository.New(pool)), nil)
	h := handlers.NewLedgerHandler(render.NewRenderer(loadTemplates(t), false), svc)
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	// A member of the owner's own workspace.
	member := owner
	member.Role = domain.RoleMember
	today := svc.Today(context.Background()).Format("2006-01-02")

	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}

	rec := do(owner, http.MethodPost, "/ledger", url.Values{"kind": {"expense"}, "date": {today}, "category": {"Rent"}, "description": {"=HYPERLINK(1)"}, "amount": {"$1,200.50"}})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=added") {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(owner, http.MethodPost, "/ledger", url.Values{"kind": {"income"}, "date": {today}, "category": {""}, "amount": {"abc"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter an amount such as 120.50.") {
		t.Fatalf("bad amount: %d", rec.Code)
	}

	body := do(owner, http.MethodGet, "/ledger", nil).Body.String()
	if !strings.Contains(body, "−$1,200.50") || !strings.Contains(body, "Rent") || !strings.Contains(body, "&#39;=HYPERLINK(1)") && !strings.Contains(body, "=HYPERLINK(1)") {
		t.Fatal("ledger should list the new expense")
	}
	if strings.Contains(do(other, http.MethodGet, "/ledger", nil).Body.String(), "1200.50") {
		t.Fatal("other workspace must not see the entry")
	}

	csv := do(owner, http.MethodGet, "/ledger?from="+today+"&to="+today+"&format=csv", nil)
	if ct := csv.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") || !strings.Contains(csv.Body.String(), "expense,Rent,'=HYPERLINK(1),-1200.50") {
		t.Fatalf("csv: %s\n%s", ct, csv.Body.String())
	}

	i := strings.Index(body, `action="/ledger/`)
	id := strings.Split(body[i+len(`action="/ledger/`):], "/")[0]

	// A member of the same workspace cannot read, export, add or delete.
	for _, c := range []struct {
		method, target string
		form           url.Values
	}{
		{http.MethodGet, "/ledger", nil},
		{http.MethodGet, "/ledger?from=" + today + "&to=" + today + "&format=csv", nil},
		{http.MethodPost, "/ledger", url.Values{"kind": {"income"}, "date": {today}, "category": {"Sales"}, "amount": {"5"}}},
		{http.MethodPost, "/ledger/" + id + "/delete", url.Values{}},
	} {
		rec := do(member, c.method, c.target, c.form)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "1200.50") {
			t.Errorf("member %s %s: status %d", c.method, c.target, rec.Code)
		}
	}
	if body := do(owner, http.MethodGet, "/ledger", nil).Body.String(); !strings.Contains(body, "−$1,200.50") || strings.Contains(body, "−$5.00") || strings.Contains(body, "$5.00") {
		t.Fatal("member requests must leave the ledger unchanged")
	}
	if rec := do(other, http.MethodPost, "/ledger/"+id+"/delete", url.Values{}); rec.Code != http.StatusNotFound {
		t.Fatalf("other workspace delete: %d", rec.Code)
	}
	// Closed books refuse both changes and say why (#1486).
	locks := repository.NewBooksLock(repository.New(pool))
	if err := locks.Close(ctx, owner.Workspace.ID, owner.User.ID, svc.Today(ctx)); err != nil {
		t.Fatal(err)
	}
	if rec := do(owner, http.MethodPost, "/ledger", url.Values{"kind": {"expense"}, "date": {today}, "category": {"Late"}, "amount": {"7"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Books are closed through") {
		t.Fatalf("add to closed books: %d", rec.Code)
	}
	if rec := do(owner, http.MethodPost, "/ledger/"+id+"/delete", url.Values{}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "This entry was not deleted, because the books are closed through") {
		t.Fatalf("delete from closed books: %d", rec.Code)
	}
	if err := locks.Reopen(ctx, owner.Workspace.ID, owner.User.ID, time.Time{}, "Correction"); err != nil {
		t.Fatal(err)
	}
	if rec := do(owner, http.MethodPost, "/ledger/"+id+"/delete", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	if strings.Contains(do(owner, http.MethodGet, "/ledger", nil).Body.String(), "1200.50") {
		t.Fatal("deleted entry still listed")
	}
}

// Only owners and administrators see the Ledger link in the side menu
// (#558); local mode, with no account, keeps it.
func TestLedgerLinkOnlyForManagers(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	for _, c := range []struct {
		name    string
		account render.AccountBar
		want    bool
	}{
		{"owner", render.AccountBar{Email: "owner@example.test", CanManageCash: true}, true},
		{"member", render.AccountBar{Email: "member@example.test"}, false},
		{"local mode", render.AccountBar{}, true},
	} {
		rec := httptest.NewRecorder()
		r.OK(rec, "notifications", &render.RenderData{Title: "Daily email", Page: "notifications", Account: c.account})
		if got := strings.Contains(rec.Body.String(), `<a href="/ledger"`); got != c.want {
			t.Errorf("%s: Ledger link shown = %v, want %v", c.name, got, c.want)
		}
	}
}
