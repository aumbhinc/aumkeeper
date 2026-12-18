package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// #541 (criterion 3, and the role part of criterion 1): a cashier who
// works for two businesses is removed from business A by A's manager
// while signed in. Everything goes through the real router.
//
//   - While still a member, the cashier can't open payroll, the hours
//     review, or review or correct their own shift.
//   - After removal, the cashier's open session on A (the business it was
//     using) is refused on every page and save, and nothing is saved.
//   - The cashier's session on business B keeps working, and a fresh
//     sign-in opens B.
//   - A's owner and manager still see the cashier's shifts, the
//     correction history, the pay run and the audit entry for the removal.
//   - Neither business sees the other's staff record or products.
//
// The app has no business switcher (a session is pinned to the business
// it first opens, #547), and invitations refuse people who already belong
// to a business, so the two memberships and the session on A are set up
// directly in the database. All records are synthetic.
func TestRemovedCashierLosesOnlyThatBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_access_removal")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	join := func(ws int, email, role, age string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO workspace_members (workspace_id, user_id, role, created_at) VALUES ($1, $2, $3, NOW() - $4::interval)`, ws, u.ID, role, age)
		return u
	}
	staff := func(ws int, first, last, email string) int {
		t.Helper()
		return count(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
			VALUES ($1, $2, $3, 'Cashier', $4, 'active', 20, 'hourly') RETURNING id`, ws, first, last, email)
	}

	// Business A: an owner and a manager (admin). Business B: an owner.
	// The cashier joined B first, then A, as a member of each, with a
	// staff record in each that carries a business-specific name.
	ownerA := newAccount(t, ctx, pool, "owner-a@removal.test")
	ownerB := newAccount(t, ctx, pool, "owner-b@removal.test")
	wsA, wsB := ownerA.Workspace.ID, ownerB.Workspace.ID
	manager := join(wsA, "manager-a@removal.test", domain.RoleAdmin, "3 days")
	const cashierEmail = "cashier@removal.test"
	cashier := join(wsB, cashierEmail, domain.RoleMember, "2 days")
	join(wsA, cashierEmail, domain.RoleMember, "1 day")
	caseyA := staff(wsA, "Casey", "Alphaworth", cashierEmail)
	caseyB := staff(wsB, "Casey", "Bravington", cashierEmail)
	exec(`INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity) VALUES ($1, 'ALF', 'Alpha Widget', 5, 2, 10)`, wsA)
	exec(`INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity) VALUES ($1, 'BRV', 'Bravo Widget', 5, 2, 10)`, wsB)

	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)
	sessions := 0
	signedIn := func(u domain.User) (*browser, []byte) {
		t.Helper()
		sessions++
		raw := sha256.Sum256([]byte(u.Email + "removal" + itoa(sessions)))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}, hash[:]
	}
	pinnedTo := func(hash []byte) int {
		t.Helper()
		var ws *int
		if err := pool.QueryRow(ctx, `SELECT workspace_id FROM sessions WHERE token_hash = $1`, hash).Scan(&ws); err != nil {
			t.Fatalf("session lookup: %v", err)
		}
		if ws == nil {
			return 0
		}
		return *ws
	}
	sessionExists := func(hash []byte) bool {
		t.Helper()
		return count(`SELECT count(*) FROM sessions WHERE token_hash = $1`, hash) == 1
	}

	ownerAB, _ := signedIn(ownerA.User)
	managerB, _ := signedIn(manager)
	ownerBB, _ := signedIn(ownerB.User)

	// The cashier's session on B opens B (their first business) and is
	// pinned to it. Their session on A is pinned to A, as a business
	// switcher would leave it.
	onB, hashB := signedIn(cashier)
	if body := onB.page("/myday"); !strings.Contains(body, "Bravington") {
		t.Fatal("the cashier's first session should open business B")
	}
	if got := pinnedTo(hashB); got != wsB {
		t.Fatalf("session B pinned to %d, want %d", got, wsB)
	}
	onA, hashA := signedIn(cashier)
	exec(`UPDATE sessions SET workspace_id = $2 WHERE token_hash = $1`, hashA, wsA)
	if body := onA.page("/myday"); !strings.Contains(body, "Alphaworth") || strings.Contains(body, "Bravington") {
		t.Fatal("the cashier's session on A should show A's staff record only")
	}

	loc := config.Location()
	var zone string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(time_zone, '') FROM workspaces WHERE id = $1`, wsA).Scan(&zone); err == nil && zone != "" {
		if l, err := time.LoadLocation(zone); err == nil {
			loc = l
		}
	}
	formTime := func(v time.Time) string { return v.In(loc).Format("2006-01-02T15:04") }

	// A past shift for A's pay run: Tuesday 10:00 to 14:00 of the last
	// full week.
	payroll := services.NewPayrollService(repository.NewPayrollRepository(repos), repository.NewTimeEntryRepository(repos), loc)
	week := payroll.LastFullWeek(ctx)
	pastIn := time.Date(week.Year(), week.Month(), week.Day()+1, 10, 0, 0, 0, loc)
	exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, $2, $3)`, caseyA, pastIn, pastIn.Add(4*time.Hour))

	// The cashier clocks a shift today at A from My day.
	onA.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}, "/myday", "msg", "in")
	onA.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"out"}}, "/myday", "msg", "out")
	var shiftID, version int
	if err := pool.QueryRow(ctx, `SELECT id, version FROM time_entries WHERE staff_id = $1 AND clock_out IS NOT NULL ORDER BY clock_in DESC LIMIT 1`, caseyA).
		Scan(&shiftID, &version); err != nil {
		t.Fatal(err)
	}
	shiftPath := "/timesheet/shifts/" + itoa(shiftID)

	// check compares a response with want: a status ("403") or "->" and
	// the start of the redirect target.
	check := func(who string, b *browser, method, path string, form url.Values, want string) {
		t.Helper()
		rec := b.do(method, path, form)
		got := itoa(rec.Code)
		if rec.Code == http.StatusSeeOther || rec.Code == http.StatusFound {
			got = "->" + rec.Header().Get("Location")
		}
		if target, redirect := strings.CutPrefix(want, "->"); redirect {
			if !strings.HasPrefix(got, "->"+target) {
				t.Errorf("%s %s %s: got %s, want a redirect to %s", who, method, path, got, target)
			}
			return
		}
		if got != want {
			t.Errorf("%s %s %s: got %s, want %s", who, method, path, got, want)
		}
	}

	// While still a member, the cashier can't open payroll or the hours
	// review, and can't review or correct their own shift.
	const forbidden = "403"
	check("cashier", onA, http.MethodGet, "/payroll", nil, forbidden)
	check("cashier", onA, http.MethodGet, "/payroll?start="+week.Format(time.DateOnly)+"&weeks=1", nil, forbidden)
	check("cashier", onA, http.MethodPost, "/payroll", url.Values{"start": {week.Format(time.DateOnly)}, "weeks": {"1"}}, forbidden)
	check("cashier", onA, http.MethodGet, "/timesheet/review", nil, forbidden)
	check("cashier", onA, http.MethodGet, shiftPath, nil, forbidden)
	check("cashier", onA, http.MethodPost, shiftPath, url.Values{"action": {"review"}, "version": {itoa(version)}}, forbidden)
	check("cashier", onA, http.MethodPost, shiftPath, url.Values{"action": {"correct"}, "version": {itoa(version)},
		"clock_in": {formTime(time.Now().Add(-9 * time.Hour))}, "clock_out": {formTime(time.Now().Add(-time.Hour))}, "reason": {"Forgot to clock in"}}, forbidden)
	check("cashier", onA, http.MethodPost, "/timesheet/shifts/new", url.Values{"staff": {itoa(caseyA)},
		"clock_in": {formTime(time.Now().Add(-30 * time.Hour))}, "clock_out": {formTime(time.Now().Add(-22 * time.Hour))}, "reason": {"Forgot to punch"}}, forbidden)
	if n := count(`SELECT count(*) FROM time_entries WHERE id = $1 AND version = $2 AND reviewed_at IS NULL`, shiftID, version); n != 1 {
		t.Fatal("the cashier changed or reviewed their own shift")
	}
	if n := count(`SELECT count(*) FROM time_entries WHERE staff_id = $1`, caseyA); n != 2 {
		t.Fatalf("the cashier added a shift for themselves: %d shifts, want 2", n)
	}
	if n := count(`SELECT count(*) FROM time_entry_changes WHERE workspace_id = $1`, wsA); n != 0 {
		t.Fatalf("the cashier's attempts left %d shift history rows", n)
	}
	if n := count(`SELECT count(*) FROM payroll_runs WHERE workspace_id = $1`, wsA); n != 0 {
		t.Fatal("the cashier saved a pay run")
	}

	// The manager corrects today's shift with a reason; the owner saves
	// the pay run for last week.
	const reason = "Till opened early for delivery 541"
	corrIn := time.Now().Add(-3 * time.Hour).Truncate(time.Minute)
	corrOut := time.Now().Add(-time.Hour).Truncate(time.Minute)
	if rec := managerB.do(http.MethodPost, shiftPath, url.Values{"action": {"correct"}, "version": {itoa(version)},
		"clock_in": {formTime(corrIn)}, "clock_out": {formTime(corrOut)}, "reason": {reason}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("manager correction: %d %s", rec.Code, rec.Body.String())
	}
	rec := ownerAB.do(http.MethodPost, "/payroll", url.Values{"start": {week.Format(time.DateOnly)}, "weeks": {"1"}})
	runPath := strings.Split(rec.Header().Get("Location"), "&")[0]
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(runPath, "/payroll?id=") {
		t.Fatalf("save pay run: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	// The cashier is on the clock at A when the manager removes them.
	onA.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}, "/myday", "msg", "in")
	openA := `SELECT count(*) FROM time_entries WHERE staff_id = $1 AND clock_out IS NULL`
	if count(openA, caseyA) != 1 {
		t.Fatal("the cashier should be on the clock at A")
	}

	// Before removal the cashier's session on A reaches A's pages.
	pages := []string{"/dashboard", "/myday", "/addorder", "/products", "/payroll", "/timesheet", "/timesheet/review", "/timeclock"}
	for _, p := range pages {
		if to := onA.do(http.MethodGet, p, nil).Header().Get("Location"); strings.HasPrefix(to, "/?err=signin") {
			t.Errorf("before removal, GET %s sent the cashier to sign in", p)
		}
	}

	// A's manager removes the cashier through the team page.
	check("manager", managerB, http.MethodPost, "/team/remove", url.Values{"user": {itoa(cashier.ID)}}, "->/team?msg=removed")
	if count(`SELECT count(*) FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, wsA, cashier.ID) != 0 {
		t.Fatal("the cashier is still a member of A")
	}

	// 1. The open session on A is refused at once: every page sends the
	// browser to sign in, and saves change nothing.
	for _, p := range append(pages, shiftPath, "/team", "/customers") {
		check("removed cashier on A", onA, http.MethodGet, p, nil, "->/?err=signin")
	}
	check("removed cashier on A", onA, http.MethodPost, "/myday/clock", url.Values{"action": {"out"}}, "->/?err=signin")
	check("removed cashier on A", onA, http.MethodPost, "/addproduct", url.Values{"name": {"Ghost Widget"}, "price": {"1.00"}}, "->/?err=signin")
	check("removed cashier on A", onA, http.MethodPost, shiftPath, url.Values{"action": {"review"}, "version": {itoa(version + 1)}}, "->/?err=signin")
	if count(openA, caseyA) != 1 {
		t.Error("the removed cashier's session clocked them out at A")
	}
	if n := count(`SELECT count(*) FROM products WHERE name = 'Ghost Widget'`); n != 0 {
		t.Error("the removed cashier's session saved a product")
	}
	if sessionExists(hashA) {
		t.Error("the removed cashier's session on A was not ended")
	}

	// 2. The same person's session on B keeps working, with B's data only.
	if !sessionExists(hashB) {
		t.Fatal("removing the cashier from A ended their session on B")
	}
	for _, p := range []string{"/myday", "/products", "/addorder", "/timesheet"} {
		body := onB.page(p)
		for _, leak := range []string{"Alphaworth", "Alpha Widget", reason} {
			if strings.Contains(body, leak) {
				t.Errorf("cashier on B: GET %s shows business A's %q", p, leak)
			}
		}
	}
	if body := onB.page("/products"); !strings.Contains(body, "Bravo Widget") {
		t.Error("cashier on B: products page should list B's product")
	}
	onB.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}, "/myday", "msg", "in")
	if count(openA, caseyB) != 1 {
		t.Error("the cashier's clock-in on B was not saved to B")
	}
	onB.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"out"}}, "/myday", "msg", "out")
	if count(openA, caseyA) != 1 {
		t.Error("clocking in and out on B touched the open shift at A")
	}
	// A fresh sign-in opens B, the only business left.
	fresh, freshHash := signedIn(cashier)
	if body := fresh.page("/myday"); !strings.Contains(body, "Bravington") || strings.Contains(body, "Alphaworth") {
		t.Error("a fresh sign-in after removal should open business B only")
	}
	if got := pinnedTo(freshHash); got != wsB {
		t.Errorf("fresh session pinned to %d, want %d", got, wsB)
	}

	// 3. A's managers keep the history: the shifts, the correction with
	// its reason, the pay run and the audit entry for the removal.
	if body := managerB.page("/timesheet/review?week=" + corrIn.In(loc).Format(time.DateOnly)); !strings.Contains(body, "Alphaworth") {
		t.Error("manager: hours review no longer lists the removed cashier's shift")
	}
	if body := managerB.page(shiftPath); !strings.Contains(body, "Alphaworth") || !strings.Contains(body, reason) || !strings.Contains(body, "Corrected") {
		t.Error("manager: the removed cashier's shift lost its correction history")
	}
	if body := managerB.page("/timesheet?week=" + week.Format(time.DateOnly)); !strings.Contains(body, "Alphaworth") {
		t.Error("manager: last week's timesheet no longer lists the removed cashier")
	}
	if body := ownerAB.page("/timeclock"); !strings.Contains(body, "Alphaworth") {
		t.Error("owner: the timeclock no longer shows the removed cashier's open shift")
	}
	for _, who := range []*browser{ownerAB, managerB} {
		if body := who.page(runPath); !strings.Contains(body, "Alphaworth") {
			t.Errorf("pay run %s no longer shows the removed cashier", runPath)
		}
	}
	// The open shift can still be closed by a manager.
	if rec := managerB.do(http.MethodPost, "/timeclock", url.Values{"staff_id": {itoa(caseyA)}, "action": {"out"}}); rec.Code != http.StatusSeeOther || count(openA, caseyA) != 0 {
		t.Errorf("manager could not clock out the removed cashier: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	events, err := repository.NewAuditStore(repos).List(ctx, wsA, ownerA.User.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e domain.AuditEvent) bool {
		return e.Subject == "role" && e.Action == "delete" && e.Actor == manager.Email && e.SubjectID == int64(cashier.ID)
	}) {
		t.Errorf("no audit entry for the manager removing the cashier: %+v", events)
	}
	if body := ownerAB.page("/data/audit"); !strings.Contains(body, manager.Email) {
		t.Error("owner: audit page does not show the manager's removal")
	}

	// Cross-tenant: A's managers never see B's records, and B's owner
	// never sees A's.
	for _, p := range []string{"/products", "/timesheet?week=" + week.Format(time.DateOnly), "/timeclock", "/payroll", "/team"} {
		for _, who := range []*browser{ownerAB, managerB} {
			if body := who.page(p); strings.Contains(body, "Bravington") || strings.Contains(body, "Bravo Widget") {
				t.Errorf("business A: GET %s shows business B's records", p)
			}
		}
		if body := ownerBB.page(p); strings.Contains(body, "Alphaworth") || strings.Contains(body, "Alpha Widget") || strings.Contains(body, reason) {
			t.Errorf("business B: GET %s shows business A's records", p)
		}
	}
	if body := ownerBB.page("/team"); !strings.Contains(body, cashierEmail) {
		t.Error("business B's team page lost the cashier")
	}
	if body := ownerAB.page("/team"); strings.Contains(body, `data-member="`+cashierEmail+`"`) {
		t.Error("business A's team page still lists the removed cashier")
	}
	if count(`SELECT count(*) FROM staff WHERE id = $1 AND workspace_id = $2`, caseyA, wsA) != 1 {
		t.Error("the removed cashier's staff record at A is gone")
	}
}
