package handlers

// The trial balance page and its CSV (#585). The first tests use stand-in
// books; TestTrialBalanceFromTheBooks reads real ones and is skipped without
// TEST_DATABASE_URL.

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/db"
	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeTrialBooks answers the trial balance only; any other call panics.
type fakeTrialBooks struct {
	BooksLocker
	err   error
	calls int
	ws    int
	user  int
	asOf  time.Time
}

func (f *fakeTrialBooks) TrialBalance(_ context.Context, ws, user int, asOf time.Time) (accounting.TrialBalance, error) {
	f.calls++
	f.ws, f.user, f.asOf = ws, user, asOf
	if f.err != nil {
		return accounting.TrialBalance{}, f.err
	}
	return accounting.TrialBalance{AsOf: asOf, TotalDebit: 123456700, TotalCredit: 123456700, Rows: []accounting.TrialRow{
		{Account: accounting.Account{ID: 1, Code: "1100", Name: "Cash on hand", Group: accounting.GroupAssets}, Debit: 123456700},
		{Account: accounting.Account{ID: 2, Code: "3100", Name: "Owner capital", Group: accounting.GroupEquity}, Credit: 123456700},
	}}, nil
}

func trialRenderer() *render.Renderer {
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	return render.NewRenderer(tpl, false)
}

func fakeTrialPage(f *fakeTrialBooks) *LedgerHandler {
	return NewLedgerHandler(trialRenderer(), services.NewLedgerService(nil, nil)).WithBooks(f)
}

func trialAccount(role string) domain.Account {
	return domain.Account{User: domain.User{ID: 7, Email: role + "@example.test"}, Workspace: &domain.Workspace{ID: 3, Name: "Shop"}, Role: role}
}

func sendTrial(h http.Handler, acct domain.Account, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec
}

func TestTrialBalanceDefaultsToTodayWhereTheBusinessIs(t *testing.T) {
	f := &fakeTrialBooks{}
	h := fakeTrialPage(f)
	// These two are 25 hours apart, so their dates always differ and at
	// least one is not the UTC date.
	for _, zone := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		acct := trialAccount(domain.RoleOwner)
		acct.Workspace.TimeZone = zone
		before := config.BusinessDate(time.Now(), loc)
		rec := sendTrial(h, acct, http.MethodGet, TrialBalancePath)
		after := config.BusinessDate(time.Now(), loc)
		if rec.Code != http.StatusOK || (!f.asOf.Equal(before) && !f.asOf.Equal(after)) {
			t.Errorf("%s: status %d, as of %s, want %s", zone, rec.Code, f.asOf, after)
		}
		if want := `name="date" value="` + f.asOf.Format(time.DateOnly) + `"`; !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: page is missing %s", zone, want)
		}
	}
	if f.ws != 3 || f.user != 7 {
		t.Errorf("read workspace %d as user %d, want the signed-in 3 and 7", f.ws, f.user)
	}
}

func TestTrialBalanceUnreadableDate(t *testing.T) {
	f := &fakeTrialBooks{}
	h := fakeTrialPage(f)
	for _, bad := range []string{"yesterday", "2026-02-30", "12/31/2026", "0001-01-01"} {
		for _, format := range []string{"", "csv"} {
			rec := sendTrial(h, trialAccount(domain.RoleOwner), http.MethodGet, TrialBalancePath+"?"+url.Values{"date": {bad}, "format": {format}}.Encode())
			body := rec.Body.String()
			if rec.Code != http.StatusBadRequest || !strings.Contains(body, "That date could not be read.") || !strings.Contains(body, `<h1 id="title">Trial balance</h1>`) {
				t.Errorf("date %q, format %q: status %d, want the page with a plain message", bad, format, rec.Code)
			}
		}
	}
	if f.calls != 0 {
		t.Errorf("the books were read %d times for a date nobody could read", f.calls)
	}
}

func TestTrialBalanceUsesTheBusinessCurrency(t *testing.T) {
	acct := trialAccount(domain.RoleOwner)
	acct.Workspace.Currency = "NPR"
	body := sendTrial(fakeTrialPage(&fakeTrialBooks{}), acct, http.MethodGet, TrialBalancePath).Body.String()
	if !strings.Contains(body, "Both sides add up to Rs 12,34,567.00.") || strings.Contains(body, "$1,234,567.00") {
		t.Error("a business in Nepalese rupees should see its amounts in rupees")
	}
}

func TestTrialBalanceRefusals(t *testing.T) {
	f := &fakeTrialBooks{}
	h := fakeTrialPage(f)
	// A member gets the ledger's own answer, for the page and the download.
	ledger := sendTrial(h, trialAccount(domain.RoleMember), http.MethodGet, "/ledger")
	for _, target := range []string{TrialBalancePath, TrialBalancePath + "?format=csv"} {
		rec := sendTrial(h, trialAccount(domain.RoleMember), http.MethodGet, target)
		if rec.Code != http.StatusForbidden || rec.Code != ledger.Code || rec.Body.String() != ledger.Body.String() {
			t.Errorf("member, %s: %d %q; the ledger answers %d %q", target, rec.Code, rec.Body.String(), ledger.Code, ledger.Body.String())
		}
	}
	if rec := sendTrial(h, trialAccount(domain.RoleOwner), http.MethodPost, TrialBalancePath); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
	if f.calls != 0 {
		t.Errorf("a refused request read the books %d times", f.calls)
	}
}

// Books that do not balance, or cannot be read, never look like a report.
func TestTrialBalanceProblemsArePlain(t *testing.T) {
	for want, err := range map[string]error{
		"Your books do not balance":                   fmt.Errorf("%w: debits 2, credits 1", accounting.ErrOutOfBalance),
		"The trial balance could not be loaded.":      errors.New("connection lost"),
		"The trial balance is unavailable right now.": nil, // no database
	} {
		h := fakeTrialPage(&fakeTrialBooks{err: err})
		if err == nil {
			h = NewLedgerHandler(trialRenderer(), nil)
		}
		for _, target := range []string{TrialBalancePath, TrialBalancePath + "?format=csv"} {
			rec := sendTrial(h, trialAccount(domain.RoleOwner), http.MethodGet, target)
			body := rec.Body.String()
			if !strings.Contains(body, want) || strings.Contains(body, "Your books balance.") || strings.Contains(body, "connection lost") ||
				strings.Contains(rec.Header().Get("Content-Type"), "csv") {
				t.Errorf("%s with %v: %d, want the page to say %q", target, err, rec.Code, want)
			}
		}
	}
}

// trialPool is a migrated database schema of its own.
func trialPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if c, err := pgxpool.New(context.Background(), dbURL); err == nil {
			c.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			c.Close()
		}
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// trialShop is a new business with the starter accounts, signed in as its
// owner, and its account IDs by code.
func trialShop(t *testing.T, pool *pgxpool.Pool, name string) (domain.Account, map[string]int64) {
	t.Helper()
	ctx := context.Background()
	accounts := repository.NewAccountRepository(repository.New(pool))
	u, err := accounts.UpsertUser(ctx, "owner@"+name+".example")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.SeedCatalog(ctx, pool, int64(ws.ID)); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	rows, err := pool.Query(ctx, `SELECT code, id FROM accounting_accounts WHERE workspace_id = $1`, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		var id int64
		if err := rows.Scan(&code, &id); err != nil {
			t.Fatal(err)
		}
		ids[code] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return domain.Account{User: u, Workspace: &ws, Role: domain.RoleOwner}, ids
}

// The issue's worked example, end to end: cash 10,000 and inventory 5,000
// against payables 3,000 and capital 12,000, so 15,000 on both sides.
func TestTrialBalanceFromTheBooks(t *testing.T) {
	pool := trialPool(t, "handlers_trial_balance")
	ctx := context.Background()
	repos := repository.New(pool)
	h := NewLedgerHandler(trialRenderer(), services.NewLedgerService(repository.NewLedgerRepository(repos), nil)).WithBooks(repository.NewBooksLock(repos))
	owner, id := trialShop(t, pool, "trial-a")
	other, _ := trialShop(t, pool, "trial-b")
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: int64(owner.Workspace.ID), Date: day, SourceKey: "opening", PostedBy: int64(owner.User.ID),
		Lines: []accounting.Line{
			{AccountID: id["1100"], DebitCents: 1000000}, {AccountID: id["1160"], DebitCents: 500000},
			{AccountID: id["2100"], CreditCents: 300000}, {AccountID: id["3100"], CreditCents: 1200000},
		}}); err != nil {
		t.Fatal(err)
	}
	// A name a spreadsheet would run as a formula.
	if err := accounting.RenameAccount(ctx, pool, int64(owner.Workspace.ID), int64(owner.User.ID), id["1160"], "=SUM(A1:A9)"); err != nil {
		t.Fatal(err)
	}
	const page, download = TrialBalancePath + "?date=2026-12-15", TrialBalancePath + "?date=2026-12-15&format=csv"

	rec := sendTrial(h, owner, http.MethodGet, page)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("page: %d %s", rec.Code, body)
	}
	for _, want := range []string{
		"Your books balance. Both sides add up to $15,000.00.",
		`Cash on hand<span class="muted">1100 · Assets</span></th><td class="num">$10,000.00</td><td class="num"></td>`,
		`<span class="muted">1160 · Assets</span></th><td class="num">$5,000.00</td><td class="num"></td>`,
		`Accounts payable<span class="muted">2100 · Liabilities</span></th><td class="num"></td><td class="num">$3,000.00</td>`,
		`Owner capital<span class="muted">3100 · Equity</span></th><td class="num"></td><td class="num">$12,000.00</td>`,
		`Total</th><td class="num">$15,000.00</td><td class="num">$15,000.00</td>`,
		`href="/ledger/trial-balance?date=2026-12-15&amp;format=csv"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}

	// The download adds up to what the page shows.
	rec = sendTrial(h, owner, http.MethodGet, download)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="trial-balance-2026-12-15.csv"` {
		t.Fatalf("csv: %d %v", rec.Code, rec.Header())
	}
	records, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil || len(records) != 6 {
		t.Fatalf("csv has %d rows, want a header, 4 accounts and a total: %v", len(records), err)
	}
	cents := func(s string) int64 {
		t.Helper()
		if s == "" {
			return 0
		}
		n, err := strconv.ParseInt(strings.Replace(s, ".", "", 1), 10, 64) // always two decimals
		if err != nil {
			t.Fatalf("csv amount %q: %v", s, err)
		}
		return n
	}
	var debit, credit int64
	for _, row := range records[1:5] {
		debit += cents(row[3])
		credit += cents(row[4])
		if strings.HasPrefix(row[1], "=") {
			t.Errorf("a formula was left live in the download: %q", row[1])
		}
	}
	total := records[5]
	if debit != cents(total[3]) || credit != cents(total[4]) {
		t.Errorf("csv rows add up to %d and %d, its total row is %v", debit, credit, total)
	}
	money := businessCurrency(httptest.NewRequest(http.MethodGet, page, nil)) // US dollars
	if want := `Total</th><td class="num">` + money.Cents(cents(total[3])) + `</td><td class="num">` + money.Cents(cents(total[4])) + `</td>`; !strings.Contains(body, want) {
		t.Errorf("the page's totals differ from the download's %v", total)
	}

	// The day before, nothing was recorded.
	if body := sendTrial(h, owner, http.MethodGet, TrialBalancePath+"?date=2026-12-14").Body.String(); !strings.Contains(body, "Nothing was recorded in your accounting books by the end of Dec 14, 2026.") {
		t.Error("the day before should show nothing recorded")
	}

	// Another business sees only its own, empty, books.
	body = sendTrial(h, other, http.MethodGet, page).Body.String()
	if !strings.Contains(body, "Nothing was recorded in your accounting books") || strings.Contains(body, "15,000.00") || strings.Contains(body, "10,000.00") {
		t.Error("another business can see this one's balances")
	}
	if body := sendTrial(h, other, http.MethodGet, download).Body.String(); strings.Contains(body, "15000.00") || !strings.Contains(body, "Total as of 2026-12-15,,0.00,0.00") {
		t.Errorf("another business's download: %s", body)
	}

	// Refused: a member, and someone who says they own this business but
	// does not in the database.
	member, intruder := owner, other
	member.Role = domain.RoleMember
	intruder.Workspace = owner.Workspace
	for name, acct := range map[string]domain.Account{"member": member, "other business's owner": intruder} {
		for _, target := range []string{page, download} {
			rec := sendTrial(h, acct, http.MethodGet, target)
			if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "Only an owner or administrator can see the ledger." {
				t.Errorf("%s, %s: %d %s", name, target, rec.Code, rec.Body.String())
			}
		}
	}

	// The ledger links here once.
	if n := strings.Count(sendTrial(h, owner, http.MethodGet, "/ledger").Body.String(), `href="/ledger/trial-balance"`); n != 1 {
		t.Errorf("the ledger links to the trial balance %d times, want 1", n)
	}
}
