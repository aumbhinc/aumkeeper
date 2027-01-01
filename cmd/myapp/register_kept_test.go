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
	// The week before sold exactly the same, and the file can't say which week
	// it is: the owner is asked. The same week again stays refused.
	earlier := []string{"register", "Kiosk", "first", day(13), "last", day(8)}
	body = read(ownerB, undated)
	seen = keepFields(t, body)
	if !strings.Contains(body, `id="same-totals"`) || !strings.Contains(body, "/register-report/kept/"+kiosk) || !strings.Contains(body, `name="other-period" value="`+kiosk+`">`) {
		t.Error("the page doesn't ask about the report with the same totals")
	}
	rec = keep(ownerB, undated, with(seen, earlier...))
	refused("the same totals for other days", rec, "exactly these totals is kept for other days")
	if n := rows(); n != 3 {
		t.Fatalf("%d reports are kept, want 3", n)
	}
	// What the owner said is about the file they looked at, not the next one.
	unticked, ticked := `name="other-period" value="`+kiosk+`">`, `name="other-period" value="`+kiosk+`" checked>`
	rec = keep(ownerB, undated, with(with(seen, earlier...), "other-period", kiosk, "seen", strings.Repeat("0", 64)))
	refused("a file that wasn't shown", rec, "This file is not the one you looked at")
	if !strings.Contains(rec.Body.String(), unticked) {
		t.Error("another file keeps the answer about the last one")
	}
	rec = keep(ownerB, undated, with(with(seen, earlier...), "other-period", kiosk, "register", " "))
	refused("no name for the register", rec, "Give the register a name")
	if !strings.Contains(rec.Body.String(), ticked) {
		t.Error("the same file loses the answer about it")
	}
	for _, same := range [][]string{{"first", day(6), "last", day(1)}, {"first", day(8), "last", day(6)}} {
		refused("the same report again", keep(ownerB, undated, with(with(seen, same...), "register", "Kiosk", "other-period", kiosk, "answer", "replace", "known", kiosk)), "already kept a report with exactly these sales")
	}
	weekBefore := keptID(keep(ownerB, undated, with(with(keepFields(t, rec.Body.String()), earlier...), "other-period", kiosk)))
	if sum := ownerB.page("/register-report/summary?days=30"); !strings.Contains(sum, "$140.00") {
		t.Error("the summary lacks the week before")
	}
	ownerB.do(http.MethodPost, "/register-report/kept/"+weekBefore+"/remove", nil)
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

// What is kept is what the page showed (#1677): the same figures, warnings
// and lists, also where the file leaves something open, and the summary
// repeats the warnings.
func TestKeptReportIsWhatWasShown(t *testing.T) {
	ctx := context.Background()
	pool, signIn := keptApp(t, ctx, "e2e_register_kept_same")
	const site = "https://app.test"
	today := config.BusinessDate(time.Now(), config.Location())
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	said := func(back int) string { return today.AddDate(0, 0, -back).Format("Jan 2") }
	// result is the part of a page that says what the report means.
	result := func(t *testing.T, body, end string) string {
		t.Helper()
		_, body, ok := strings.Cut(body, `<div class="figures">`)
		body, _, ok2 := strings.Cut(body, end)
		if !ok || !ok2 {
			t.Fatal("the page shows no result")
		}
		body = strings.ReplaceAll(body, " See the rows left out below.", "")
		return body[:strings.LastIndex(body, "</section>")]
	}
	for name, c := range map[string]struct {
		file    string
		kept    []string // on the kept report
		summary []string
		without string // not in the summary
	}{
		"no discounts, tax unclear": {
			file:    "Date,Item,Qty,Gross,Tax,Total cost\n" + day(2) + ",Mug,2,20.00,1.60,8.00\n" + day(1) + ",Tea,1,5.00,0.40,2.00\n",
			kept:    []string{"The file has no discounts column", "The file leaves something open"},
			summary: []string{"The file has no discounts column", "whether &#34;Gross&#34; includes the tax", "Some reports don&#39;t take off discounts, and some don&#39;t say if tax is in them"},
			without: "After discounts, before tax",
		},
		"rows that can't be read": {
			file:    "Date,Item,Qty,Net sales,Total cost\n" + day(2) + ",Mug,2,20.00,9.00\n" + day(2) + ",Tea,1,5.oo,2.00\n" + day(2) + ",Cup,1,5.00,2.00\n",
			kept:    []string{"1 row could not be read and is not in these figures.", "The file leaves something open", "1 row of the file left out"},
			summary: []string{"1 row could not be read and is not in these figures."},
			without: "below.</div>",
		},
		"two shops": {
			file:    "Date,Location,Item,Qty,Net sales\n" + day(2) + ",North,Mug,2,20.00\n" + day(2) + ",South,Tea,1,5.00\n",
			kept:    []string{"&#34;Location&#34; has 2 different values"},
			summary: []string{"&#34;Location&#34; has 2 different values"},
		},
		"its own total differs": {
			file:    "Date,Item,Qty,Net sales\n" + day(2) + ",Mug,2,20.00\n" + day(2) + ",Tea,1,5.00\nTotal,,3,24.00\n",
			kept:    []string{"The report&#39;s own total is $24.00, but its rows add up to $25.00"},
			summary: []string{"The report&#39;s own total is $24.00, but its rows add up to $25.00"},
		},
		"weighed goods at today's cost": {
			file: "Date,Receipt,Item,Qty,Net sales\n" + day(2) + ",1,Ham,0.333,2.00\n" + day(2) + ",2,Ham,0.333,2.00\n" + day(2) + ",3,Ham,0.333,2.00\n" + day(2) + ",4,Ham,0.333,2.00\n",
			kept: []string{"$1.34"},
		},
		"a week in the heading, closed on its last days": {
			file:    "From " + day(5) + " To " + day(1) + "\nDate,Item,Qty,Net sales\n" + day(5) + ",Mug,2,20.00\n" + day(3) + ",Tea,1,5.00\n",
			kept:    []string{"It counts in the summary for 5 days."},
			summary: []string{"No report for 2 of these 7 days", "Your report has no sales for " + said(4) + ", " + said(2) + " – " + said(1)},
		},
		"this month, not over yet": {
			file:    "From " + day(3) + " To " + day(-9) + "\nDate,Item,Qty,Net sales\n" + day(3) + ",Mug,2,20.00\n" + day(1) + ",Tea,1,5.00\n",
			summary: []string{"No report for 4 of these 7 days", "Your report has no sales for " + said(2)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			acct := newAccount(t, ctx, pool, fmt.Sprintf("same%d@kept.test", len(name)))
			if _, err := pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost) VALUES ($1, 'HAM', 'Ham', 6, 1.00)`, acct.Workspace.ID); err != nil {
				t.Fatal(err)
			}
			b := signIn(acct.User.ID)
			read := postReport(b, "/register-report", site, c.file, nil).Body.String()
			rec := postReport(b, "/register-report/keep", site, c.file, with(keepFields(t, read), "register", "Main register"))
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("not kept: %d", rec.Code)
			}
			kept := b.page(rec.Header().Get("Location"))
			if want, got := result(t, read, `<div class="sec"><div><h2 id="h-read"`), result(t, kept, `<section id="about"`); want != got {
				t.Errorf("shown:\n%s\n\nkept:\n%s", want, got)
			}
			_, period, _ := strings.Cut(read, `<div class="subtitle">`)
			if period, _, _ = strings.Cut(period, "</div>"); !strings.Contains(kept, period) {
				t.Errorf("the kept report isn't for %s", period)
			}
			if strings.Contains(read, "banner warn") != strings.Contains(read, "The warnings on this page are kept with the report") && !strings.Contains(name, "own total") {
				t.Error("the form doesn't say what happens with the warnings")
			}
			summary := b.page("/register-report/summary")
			for page, want := range map[string][]string{kept: c.kept, summary: c.summary} {
				for _, w := range want {
					if !strings.Contains(page, w) {
						t.Errorf("the page %.30q lacks %q", page[strings.Index(page, "<h1"):], w)
					}
				}
			}
			if c.without != "" && strings.Contains(summary, c.without) {
				t.Errorf("the summary says %q", c.without)
			}
		})
	}

	// The days that only the owner knows are kept as theirs, and a file
	// read in one currency isn't kept in another.
	acct := newAccount(t, ctx, pool, "days@kept.test")
	b := signIn(acct.User.ID)
	const undated = "Item,Quantity,Net sales\nTea,9,45.00\n"
	seen := keepFields(t, postReport(b, "/register-report", site, undated, nil).Body.String())
	days := with(seen, "register", "Main register", "first", day(3), "last", day(2))
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	if rec := postReport(b, "/register-report/keep", site, undated, days); rec.Code != http.StatusConflict {
		t.Errorf("another currency: %d", rec.Code)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'US', currency = 'USD' WHERE id = $1`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	rec := postReport(b, "/register-report/keep", site, undated, days)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("days from the owner: %d", rec.Code)
	}
	const entered = "The days here are the ones you entered."
	if !strings.Contains(b.page(rec.Header().Get("Location")), entered) || !strings.Contains(b.page("/register-report/summary"), entered) {
		t.Error("nothing says that the days are the owner's")
	}
}

// Three ways a kept report could mislead (#1677): a corrected report that
// takes a sale off a day, a day that wasn't over yet, and a summary read as
// the whole business's profit.
func TestKeptReportDaysWithoutSales(t *testing.T) {
	ctx := context.Background()
	pool, signIn := keptApp(t, ctx, "e2e_register_kept_quiet")
	const site = "https://app.test"
	today := config.BusinessDate(time.Now(), config.Location())
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	said := func(back int) string { return today.AddDate(0, 0, -back).Format("Jan 2") }
	acct := newAccount(t, ctx, pool, "quiet@kept.test")
	b := signIn(acct.User.ID)
	const head = "Date,Item,Quantity,Net sales,Total cost\n"
	read := func(file string) string {
		return postReport(b, "/register-report", site, file, nil).Body.String()
	}
	keep := func(file string, more ...string) *httptest.ResponseRecorder {
		t.Helper()
		return postReport(b, "/register-report/keep", site, file, with(keepFields(t, read(file)), append([]string{"register", "Main register"}, more...)...))
	}
	has := func(what, page string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s lacks %q", what, w)
			}
		}
	}

	wrong := head + day(4) + ",Tea,1,10.00,4.00\n" + day(3) + ",Tea,2,20.00,8.00\n" + day(2) + ",Tea,1,10.00,4.00\n"
	if rec := keep(wrong); rec.Code != http.StatusSeeOther {
		t.Fatalf("not kept: %d", rec.Code)
	}
	// The middle day's sale belongs to the day after it.
	corrected := head + day(4) + ",Tea,1,10.00,4.00\n" + day(2) + ",Tea,3,30.00,12.00\n"
	has("the page of the correction", read(corrected), "$40.00", "This file covers "+said(3)+" and has no sales then. If you use it, no sales are counted for that day")
	if rec := keep(corrected); rec.Code != http.StatusConflict {
		t.Errorf("kept without an answer: %d", rec.Code)
	}
	rec := keep(corrected, "answer", "replace")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the correction isn't kept: %d", rec.Code)
	}
	newer := strings.TrimSuffix(rec.Header().Get("Location"), "?done=kept")
	sum := b.page("/register-report/summary")
	has("the summary", sum, "$40.00", "Your report has no sales for "+said(3), "No report for 4 of these 7 days",
		"Cost of what was sold on your register", "Gross profit from your register", "Rent, wages and other costs are not taken off, and sales made in AumKeeper are not in it")
	if strings.Contains(sum, "$60.00") || strings.Contains(sum, "before the day was over") {
		t.Error("the moved sale counts twice, or a finished day is called unfinished")
	}

	// The first report again: nothing would double, and the page says why it
	// doesn't count and how it could.
	page := read(wrong)
	has("the page of a replaced report", page, "already kept a report with exactly these sales", "a newer report took its place")
	if strings.Contains(page, "would double your sales") {
		t.Error("a report that isn't counted is said to double sales")
	}

	// The day without sales is filled in without a question.
	missed := head + day(3) + ",Tea,1,5.00,2.00\n"
	if strings.Contains(read(missed), "Some of these days are already kept") {
		t.Error("a day without sales asks what to do with it")
	}
	if rec := keep(missed); rec.Code != http.StatusSeeOther {
		t.Errorf("a missed day: %d", rec.Code)
	}
	has("the summary", b.page("/register-report/summary"), "$45.00")
	has("the replaced day", b.page(newer), "counts in the summary for "+said(4)+", "+said(2))

	// Today's report is kept before today is over.
	noon := head + day(0) + ",Tea,1,7.00,2.00\n"
	has("today's report", read(noon), "Today isn&#39;t over yet")
	if strings.Contains(read(head+day(1)+",Tea,1,7.00,2.00\n"), "over yet") {
		t.Error("yesterday isn't over")
	}
	rec = keep(noon)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("today's report: %d", rec.Code)
	}
	has("the kept report", b.page(rec.Header().Get("Location")), "wasn&#39;t over when it was kept")
	// As if that was yesterday.
	if _, err := pool.Exec(ctx, `WITH i AS (UPDATE pos_imports SET first_day = first_day - 1, through_day = through_day - 1, last_day = last_day - 1, created_at = created_at - INTERVAL '24 hours' WHERE workspace_id = $1 AND first_day = $2::date RETURNING id),
		d AS (UPDATE pos_import_days SET day = day - 1 WHERE import_id = (SELECT id FROM i)) UPDATE pos_import_facts SET day = day - 1 WHERE import_id = (SELECT id FROM i)`, acct.Workspace.ID, day(0)); err != nil {
		t.Fatal(err)
	}
	has("the summary a day later", b.page("/register-report/summary"), "$52.00",
		// Many shops export after closing. Then nothing is missing, and the same report can't be kept again.
		"Your report for "+said(1)+" was kept before the day was over. If you sold anything after that, export that day again")
}

// The largest file, through the whole app.
func TestKeepLargestRegisterReport(t *testing.T) {
	ctx := context.Background()
	pool, signIn := keptApp(t, ctx, "e2e_register_kept_large")
	b := signIn(newAccount(t, ctx, pool, "large@kept.test").User.ID)
	yesterday := config.BusinessDate(time.Now(), config.Location()).AddDate(0, 0, -1).Format(time.DateOnly)
	var file strings.Builder
	file.WriteString("Date,UPC,Item,Quantity,Net sales\n")
	for n := range 9_990 {
		fmt.Fprintf(&file, "%s,4%011d,Product %d,1,1.99\n", yesterday, n, n)
	}
	seen := keepFields(t, postReport(b, "/register-report", "https://app.test", file.String(), nil).Body.String())
	start := time.Now()
	rec := postReport(b, "/register-report/keep", "https://app.test", file.String(), with(seen, "register", "Main register"))
	kept := time.Since(start)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("not kept: %d", rec.Code)
	}
	start = time.Now()
	if page := b.page("/register-report/summary"); !strings.Contains(page, "$19,880.10") {
		t.Error("the summary lacks the sales")
	}
	t.Logf("kept in %v, summary in %v", kept, time.Since(start))
}
