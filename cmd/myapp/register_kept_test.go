package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

var hiddenField = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// keepFields are the hidden fields of the keep form on a result page.
func keepFields(t *testing.T, body string) map[string]string {
	t.Helper()
	_, form, ok := strings.Cut(body, `action="/register-report/keep#keep"`)
	if !ok {
		t.Fatal("the result page has no form to keep the report")
	}
	out := map[string]string{}
	for _, m := range hiddenField.FindAllStringSubmatch(form, -1) {
		out[m[1]] = m[2]
	}
	if len(out["seen"]) != 64 {
		t.Fatalf("hidden fields %v", out)
	}
	return out
}

func with(fields map[string]string, more ...string) map[string]string {
	out := map[string]string{}
	for k, v := range fields {
		out[k] = v
	}
	for i := 0; i < len(more); i += 2 {
		out[more[i]] = more[i+1]
	}
	return out
}

func keptApp(t *testing.T, ctx context.Context, schema string) (pool *pgxpool.Pool, signIn func(id int) *browser) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool = isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	return pool, func(id int) *browser {
		t.Helper()
		token := fmt.Sprintf("%043d", id)
		if err := accounts.CreateSession(ctx, id, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
}

// Keeping a report through the real router (#1677): only what the owner saw,
// once, apart from AumKeeper's own records, and undone without a trace but
// the audit history.
func TestKeepRegisterReport(t *testing.T) {
	ctx := context.Background()
	pool, signIn := keptApp(t, ctx, "e2e_register_kept")
	owner, other := newAccount(t, ctx, pool, "owner@kept.test"), newAccount(t, ctx, pool, "other@kept.test")
	accounts := repository.NewAccountRepository(repository.New(pool))
	staff, err := accounts.UpsertUser(ctx, "member@kept.test")
	if err != nil {
		t.Fatal(err)
	}
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, staff.ID); err != nil {
		t.Fatal(err)
	}
	// A sale of AumKeeper's own, yesterday.
	today := config.BusinessDate(time.Now(), config.Location())
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	if _, err := pool.Exec(ctx, `WITH c AS (INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Own', 'Sale') RETURNING id)
		INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status) SELECT $1, id, 1, $2::date, 77.70, 77.70, 'fulfilled' FROM c`, ws, day(1)); err != nil {
		t.Fatal(err)
	}
	ownerB, otherB, memberB := signIn(owner.User.ID), signIn(other.User.ID), signIn(staff.ID)
	const site = "https://app.test"
	read := func(b *browser, content string) string {
		t.Helper()
		rec := postReport(b, "/register-report", site, content, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("reading: %d", rec.Code)
		}
		return rec.Body.String()
	}
	keep := func(b *browser, content string, fields map[string]string) *httptest.ResponseRecorder {
		return postReport(b, "/register-report/keep", site, content, fields)
	}
	keptID := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		m := regexp.MustCompile(`^/register-report/kept/(\d+)\?done=kept$`).FindStringSubmatch(rec.Header().Get("Location"))
		if rec.Code != http.StatusSeeOther || m == nil {
			_, problem, _ := strings.Cut(rec.Body.String(), `role="alert">`)
			t.Fatalf("not kept: %d %.300s", rec.Code, problem)
		}
		return m[1]
	}
	refused := func(what string, rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, want) || !strings.Contains(body, "Nothing from this file was saved") {
			t.Errorf("%s: %d, want the page to say %q", what, rec.Code, want)
		}
	}
	rows := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pos_imports`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	const head = "Date,Receipt,Customer,Item,Quantity,Net sales,Total cost\n"
	week := head + day(3) + ",R1,Rosa Keptson,Tea,2,10.00,4.00\n" + day(3) + ",R2,Rosa Keptson,Tea,1,5.00,2.00\n" + day(2) + ",R3,,Lamp,1,20.00,25.00\n"

	if page := ownerB.page("/register-report/summary"); !strings.Contains(page, "You haven&#39;t kept a register report yet") {
		t.Error("the empty summary has no words")
	}
	if page := ownerB.page("/register-report/kept"); !strings.Contains(page, `href="/register-report"`) {
		t.Error("the empty history has no next step")
	}

	// Reading saves nothing, and only the file that was read can be kept.
	memberB.do(http.MethodGet, "/register-report", nil) // a session's first visit is noted
	before := everyTable(t, ctx, pool)
	seen := keepFields(t, read(ownerB, week))
	refused("another file", keep(ownerB, week+day(1)+",R4,,Tea,1,5.00,2.00\n", with(seen, "register", "Main register")), "This file is not the one you looked at")
	refused("no fingerprint", keep(ownerB, week, map[string]string{"register": "Main register"}), "This file is not the one you looked at")
	refused("no register", keep(ownerB, week, with(seen, "register", "  ")), "Give the register a name")
	if rec := keep(memberB, week, with(seen, "register", "Main register")); rec.Code != http.StatusForbidden {
		t.Errorf("a member keeps a report: %d", rec.Code)
	}
	if rec := postReport(ownerB, "/register-report/keep", "https://elsewhere.test", week, with(seen, "register", "Main register")); rec.Code != http.StatusForbidden {
		t.Errorf("a form on another site: %d", rec.Code)
	}
	for name, sum := range everyTable(t, ctx, pool) {
		if sum != before[name] {
			t.Errorf("table %s changed before anything was kept", name)
		}
	}

	first := keptID(keep(ownerB, week, with(seen, "register", "Main register")))
	for name, sum := range everyTable(t, ctx, pool) {
		if !strings.HasPrefix(name, "pos_import") && name != "audit_events" && sum != before[name] {
			t.Errorf("keeping a report changed %s", name)
		}
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT string_agg(f::text, '|') || (SELECT string_agg(i::text, '|') FROM pos_imports i) FROM pos_import_facts f`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "Rosa") || strings.Contains(stored, "R1") {
		t.Errorf("a customer or a receipt number is stored: %s", stored)
	}

	page := ownerB.page("/register-report/kept/" + first + "?done=kept")
	for _, want := range []string{"The report is kept.", "$35.00", "$4.00", "week.csv", "owner@kept.test", "It counts in the summary for 2 days.", "Products losing money", `action="/register-report/kept/` + first + `/remove"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the kept report lacks %q", want)
		}
	}
	if page := ownerB.page("/register-report/kept"); !strings.Contains(page, `href="/register-report/kept/`+first+`"`) || !strings.Contains(page, "$35.00") {
		t.Error("the history lacks the report")
	}

	// The same sales again, in another order: never twice.
	shuffled := head + day(2) + ",9,,Lamp,1,20.00,25.00\n" + day(3) + ",8,,Tea,3,15.00,6.00\n"
	if body := read(ownerB, shuffled); !strings.Contains(body, "already kept a report with exactly these sales") || !strings.Contains(body, "/register-report/kept/"+first) || strings.Contains(body, "/register-report/keep#keep") {
		t.Error("the same sales can be kept again")
	}
	if rec := keep(ownerB, week, with(seen, "register", "Second register", "answer", "both", "known", first)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "exactly these sales") {
		t.Errorf("the same report twice: %d", rec.Code)
	}

	// Corrected figures for one of the days, and one day more.
	fixed := head + day(2) + ",1,,Lamp,1,30.00,25.00\n" + day(1) + ",2,,Tea,1,5.00,2.00\n"
	body := read(ownerB, fixed)
	seen = keepFields(t, body)
	if seen["known"] != first || !strings.Contains(body, "$20.00") || !strings.Contains(body, "this file: $30.00") {
		t.Errorf("the page doesn't show the day that is kept already: known %q", seen["known"])
	}
	refused("an overlap without an answer", keep(ownerB, fixed, with(seen, "register", "Main register")), "Main register already has a report for ")
	refused("counting both in one register", keep(ownerB, fixed, with(seen, "register", "main REGISTER", "answer", "both")), "Main register already has a report for ")
	refused("replacing under a new name", keep(ownerB, fixed, with(seen, "register", "Till", "answer", "replace")), "already kept under another name: Main register")
	refused("an answer about a report that wasn't shown", keep(ownerB, fixed, with(seen, "register", "Main register", "answer", "replace", "known", "")), "Say below what to do with it.")
	second := keptID(keep(ownerB, fixed, with(seen, "register", "Main register", "answer", "replace")))
	if page := ownerB.page("/register-report/kept"); !strings.Contains(page, "counts for 1 of 2 days") {
		t.Error("the history doesn't say that a day was replaced")
	}

	// 15 + 30 + 5 on the register, 77.70 of AumKeeper's own, never added.
	sum := ownerB.page("/register-report/summary")
	for _, want := range []string{"$50.00", "$77.70", "$17.00", "Sales made in AumKeeper", "not added to your register", "No report for 4 of these 7 days", "No report"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the summary lacks %q", want)
		}
	}
	if strings.Contains(sum, "$127.70") || strings.Contains(sum, "$70.00") {
		t.Error("the summary adds what must stay apart")
	}
	if sum := ownerB.page("/register-report/summary?days=30"); !strings.Contains(sum, "No report for 27 of these 30 days") || !strings.Contains(sum, "$50.00") {
		t.Error("the 30 day summary is wrong")
	}

	// Totals without days: the owner gives them, and a week stays a week.
	undated := "Item,Quantity,Net sales\nTea,9,45.00\n"
	seen = keepFields(t, read(ownerB, undated))
	refused("no days", keep(ownerB, undated, with(seen, "register", "Kiosk")), "Enter the first and the last day")
	refused("days to come", keep(ownerB, undated, with(seen, "register", "Kiosk", "first", day(6), "last", day(-1))), "days that haven&#39;t come yet")
	refused("days the wrong way round", keep(ownerB, undated, with(seen, "register", "Kiosk", "first", day(1), "last", day(6))), "The last day is before the first day")
	rec := keep(ownerB, undated, with(seen, "register", "Kiosk", "first", day(6), "last", day(1)))
	refused("a new register on kept days", rec, "already kept under another name")
	seen = keepFields(t, rec.Body.String())
	kiosk := keptID(keep(ownerB, undated, with(seen, "register", "Kiosk", "first", day(6), "last", day(1), "answer", "both")))
	if sum = ownerB.page("/register-report/summary"); !strings.Contains(sum, "$95.00") || !strings.Contains(sum, "Totals for several days") || !strings.Contains(sum, "Kiosk: No report for 1 of these 7 days") {
		t.Error("the summary lacks the week's total of the second register")
	}
	one := "Item,Quantity,Net sales\nTea,1,4.00\n"
	seen = keepFields(t, read(ownerB, one))
	seen = keepFields(t, keep(ownerB, one, with(seen, "register", "Kiosk", "first", day(2), "last", day(2))).Body.String())
	refused("one day out of a week's total", keep(ownerB, one, with(seen, "register", "Kiosk", "first", day(2), "last", day(2), "answer", "replace")), "one total can&#39;t be split")

	// Another business: nothing to read, nothing to remove.
	if rec := otherB.do(http.MethodGet, "/register-report/kept/"+first, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business reads the report: %d", rec.Code)
	}
	otherB.do(http.MethodPost, "/register-report/kept/"+first+"/remove", nil)
	if rec := memberB.do(http.MethodPost, "/register-report/kept/"+first+"/remove", nil); rec.Code != http.StatusForbidden {
		t.Errorf("a member removes a report: %d", rec.Code)
	}
	if n := rows(); n != 3 {
		t.Fatalf("%d reports are kept, want 3", n)
	}
	if page := otherB.page("/register-report/kept") + otherB.page("/register-report/summary?days=30") + read(otherB, fixed); strings.Contains(page, "$50.00") || strings.Contains(page, "/register-report/kept/"+first) || strings.Contains(page, "already kept") {
		t.Error("another business sees the reports")
	}

	// The export has all three tables, for this business only.
	files := zipFiles(t, ownerB.do(http.MethodGet, "/data/export.zip", nil).Body.Bytes())
	theirs := zipFiles(t, otherB.do(http.MethodGet, "/data/export.zip", nil).Body.Bytes())
	for name, want := range map[string]string{"register_reports.csv": "week.csv", "register_report_sales.csv": "Lamp", "register_report_days.csv": "main register"} {
		found := false
		for file, content := range files {
			found = found || strings.HasSuffix(file, name) && strings.Contains(content, want)
		}
		for file, content := range theirs {
			if strings.HasSuffix(file, name) && strings.Contains(content, want) {
				t.Errorf("another business's export has %s", want)
			}
		}
		if !found {
			t.Errorf("the export lacks %s with %q", name, want)
		}
	}

	// Undo: the corrected day goes back to the first report.
	if rec := ownerB.do(http.MethodPost, "/register-report/kept/"+second+"/remove", nil); rec.Header().Get("Location") != "/register-report/kept?done=removed" {
		t.Fatalf("remove: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := ownerB.do(http.MethodPost, "/register-report/kept/"+second+"/remove", nil); rec.Header().Get("Location") != "/register-report/kept?done=gone" {
		t.Errorf("a second tap: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	ownerB.do(http.MethodPost, "/register-report/kept/"+kiosk+"/remove", nil)
	if sum = ownerB.page("/register-report/summary"); !strings.Contains(sum, "$35.00") || strings.Contains(sum, "Kiosk") {
		t.Error("removing the correction didn't bring the first report back")
	}
	audit := ownerB.page("/data/audit")
	for _, want := range []string{"register report #" + second, "removed Main register, " + day(2) + " to " + day(1) + ", giving 1 day back"} {
		if !strings.Contains(audit, want) {
			t.Errorf("the audit history lacks %q", want)
		}
	}
	for _, path := range []string{"/register-report/kept/0", "/register-report/kept/x", "/register-report/kept/" + second, "/register-report/nothing"} {
		if rec := ownerB.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

// "Today" is the business's own. Two time zones 25 hours apart never share a
// date: the day that is today for one hasn't come yet for the other.
func TestKeepRegisterReportBusinessDay(t *testing.T) {
	ctx := context.Background()
	pool, signIn := keptApp(t, ctx, "e2e_register_kept_day")
	const csv = "Date,Item,Quantity,Net sales\n%s,Tea,1,5.00\n"
	early, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	late, err := time.LoadLocation("Pacific/Pago_Pago")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	content := fmt.Sprintf(csv, now.In(early).Format(time.DateOnly))
	for loc, wantKept := range map[*time.Location]bool{early: true, late: false} {
		acct := newAccount(t, ctx, pool, strings.ToLower(loc.String()[8:])+"@day.test")
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = $2 WHERE id = $1`, acct.Workspace.ID, loc.String()); err != nil {
			t.Fatal(err)
		}
		b := signIn(acct.User.ID)
		seen := keepFields(t, postReport(b, "/register-report", "https://app.test", content, nil).Body.String())
		rec := postReport(b, "/register-report/keep", "https://app.test", content, with(seen, "register", "Main register"))
		if kept := rec.Code == http.StatusSeeOther; kept != wantKept || !kept && !strings.Contains(rec.Body.String(), "a day that hasn&#39;t come yet") {
			t.Errorf("%s: %d, want kept %v", loc, rec.Code, wantKept)
		}
		// The summary ends the day before the business's own today.
		yesterday := now.In(loc).AddDate(0, 0, -1)
		content := fmt.Sprintf(csv, yesterday.Format(time.DateOnly))
		seen = keepFields(t, postReport(b, "/register-report", "https://app.test", content, nil).Body.String())
		if rec := postReport(b, "/register-report/keep", "https://app.test", content, with(seen, "register", "Main register")); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: yesterday's report: %d", loc, rec.Code)
		}
		page := b.page("/register-report/summary")
		if !strings.Contains(page, yesterday.AddDate(0, 0, -6).Format("Jan 2, 2006")+" – "+yesterday.Format("Jan 2, 2006")) || !strings.Contains(page, "No report for 6 of these 7 days") {
			t.Errorf("%s: the summary isn't for the 7 days up to yesterday", loc)
		}
	}
}
