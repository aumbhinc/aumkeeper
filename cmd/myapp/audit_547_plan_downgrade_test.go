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
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Workflow audit #547, criterion 3: after a plan downgrade or a trial that
// ends, the server refuses what the plan no longer includes (Aum, checked
// per request, with the same session and no new sign-in) and keeps manual
// data readable and writable for every role that could read and write it
// before. The business time zone setting after a trial (named in the 14 Dec
// comments on #547) is settled here too: owner saves, member is refused.
// A second business that stays on Intelligent is never affected.
// All records are synthetic.
func TestAudit547PlanDowngradeRefusesAumKeepsManualData(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	old := newAssistantModel
	newAssistantModel = func() assistant.Interpreter { return scriptedModel{} }
	t.Cleanup(func() { newAssistantModel = old })
	t.Setenv("AUM_GUIDE", "")
	guide := new(countingGuide)
	oldGuide := newGuideModel
	newGuideModel = func() handlers.GuideModel { return guide }
	t.Cleanup(func() { newGuideModel = oldGuide })

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_audit547_downgrade")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a := newAccount(t, ctx, pool, "audit547-plan-a@example.test")
	b := newAccount(t, ctx, pool, "audit547-plan-b@example.test")
	wsA, wsB := a.Workspace.ID, b.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "audit547-plan-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, wsA, member.ID); err != nil {
		t.Fatal(err)
	}
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	cust, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: wsA, FirstName: "Paid", LastName: "Era", Status: domain.CustomerActive})
	if err != nil {
		t.Fatal(err)
	}

	// Both businesses pay for Intelligent and are past the free month, so
	// only the plan decides.
	if _, err := pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second'`); err != nil {
		t.Fatal(err)
	}
	setPlan := func(ws int, status, plan string, trialEnd time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = $2, plan = $3, trial_ends_at = $4 WHERE workspace_id = $1`, ws, status, plan, trialEnd); err != nil {
			t.Fatal(err)
		}
	}
	paid := func(ws int) { setPlan(ws, domain.SubActive, domain.PlanIntelligent, time.Now().Add(24*time.Hour)) }
	paid(wsA)
	paid(wsB)

	n := 0
	login := func(u domain.User) *browser {
		t.Helper()
		n++
		tok := strings.Repeat("p", 40) + itoa(n)
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}
	}
	owner, mem, other := login(a.User), login(member), login(b.User)

	// aum reports the status of Aum's server routes and whether the model ran.
	aum := func(br *browser) (command, drafting int, modelCalled bool) {
		t.Helper()
		post := func(path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://app.test")
			for k, v := range br.cookies {
				req.AddCookie(&http.Cookie{Name: k, Value: v})
			}
			rec := httptest.NewRecorder()
			br.app.ServeHTTP(rec, req)
			return rec
		}
		before := guide.calls
		command = post("/assistant/command", `{"text":"hello"}`).Code
		drafting = post("/assistant/guide", `{"question":"Field: Note.","draft":true}`).Code
		return command, drafting, guide.calls != before
	}
	refused := func(when, who string, br *browser) {
		t.Helper()
		command, drafting, called := aum(br)
		if command != http.StatusPaymentRequired || drafting != http.StatusPaymentRequired || called {
			t.Errorf("%s, %s: Aum command %d, drafting %d, model called %t; want 402, 402, false", when, who, command, drafting, called)
		}
		for _, path := range []string{"/assistant/product-photo", handlers.InvoicePhotoPath, "/assistant/tools/sale_draft_status"} {
			req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://app.test")
			for k, v := range br.cookies {
				req.AddCookie(&http.Cookie{Name: k, Value: v})
			}
			rec := httptest.NewRecorder()
			br.app.ServeHTTP(rec, req)
			if rec.Code != http.StatusPaymentRequired {
				t.Errorf("%s, %s: %s got %d, want 402", when, who, path, rec.Code)
			}
		}
	}

	// On the paid plan Aum answers, for the owner and a member alike.
	for who, br := range map[string]*browser{"owner": owner, "member": mem} {
		if command, drafting, called := aum(br); command != http.StatusOK || drafting != http.StatusOK || !called {
			t.Fatalf("paid plan, %s: Aum command %d, drafting %d, model called %t", who, command, drafting, called)
		}
	}

	zones := []string{"America/Chicago", "Europe/Paris", "Asia/Tokyo", "Pacific/Auckland"}
	count := func(sql string, args ...any) (c int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	zone := func(ws int) (z string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE id = $1`, ws).Scan(&z); err != nil {
			t.Fatal(err)
		}
		return z
	}
	downgrades := []struct {
		name string
		set  func()
	}{
		{"subscription canceled", func() { setPlan(wsA, domain.SubCanceled, domain.PlanIntelligent, time.Now().Add(24*time.Hour)) }},
		{"plan changed to free", func() { setPlan(wsA, domain.SubActive, domain.PlanFree, time.Now().Add(24*time.Hour)) }},
		{"card trial ended", func() { setPlan(wsA, domain.SubTrialing, domain.PlanIntelligent, time.Now().Add(-time.Minute)) }},
		{"sign-up trial ended", func() { setPlan(wsA, domain.SubTrialing, "trial", time.Now().Add(-time.Minute)) }},
	}
	for i, d := range downgrades {
		// Same sessions throughout: the plan is read on every request.
		paid(wsA)
		if command, _, _ := aum(owner); command != http.StatusOK {
			t.Fatalf("%s: restoring the paid plan did not restore Aum (%d)", d.name, command)
		}
		d.set()

		refused(d.name, "owner", owner)
		refused(d.name, "member", mem)
		if command, drafting, called := aum(other); command != http.StatusOK || drafting != http.StatusOK || !called {
			t.Errorf("%s: business B (still paid) got Aum command %d, drafting %d, model called %t", d.name, command, drafting, called)
		}

		// Manual data stays readable, for the roles that could read it.
		for who, br := range map[string]*browser{"owner": owner, "member": mem} {
			if body := br.page("/customers/" + itoa(cust.ID) + "/edit"); !strings.Contains(body, "Paid") {
				t.Errorf("%s, %s: customer record is not readable", d.name, who)
			}
			br.page("/products")
			br.page("/invoices")
			br.page("/dashboard")
		}
		if rec := owner.do(http.MethodGet, "/data/export.zip", nil); rec.Code != http.StatusOK {
			t.Errorf("%s: owner's data export got %d", d.name, rec.Code)
		}
		if rec := mem.do(http.MethodGet, "/data/export.zip", nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s: a member's data export got %d, want 403 (role, not plan)", d.name, rec.Code)
		}

		// Manual saves keep working and are not sent to a plan page.
		before := count(`SELECT count(*) FROM customers WHERE workspace_id = $1`, wsA)
		rec := owner.do(http.MethodPost, "/addcustomer", url.Values{"firstName": {"Free"}, "lastName": {d.name}, "status": {domain.CustomerActive}})
		if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "plan=ended") {
			t.Errorf("%s: owner's manual save got %d %q", d.name, rec.Code, rec.Header().Get("Location"))
		}
		if after := count(`SELECT count(*) FROM customers WHERE workspace_id = $1`, wsA); after != before+1 {
			t.Errorf("%s: owner's customer was not saved (%d before, %d after)", d.name, before, after)
		}

		// The business time zone: the owner may change it on any plan; a
		// member may not; the other business never moves.
		z := zones[i]
		bZone := zone(wsB)
		rec = owner.do(http.MethodPost, "/data/time-zone", url.Values{"time_zone": {z}})
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/data?saved=time-zone" || zone(wsA) != z {
			t.Errorf("%s: owner's time zone save got %d %q, stored %q, want %q", d.name, rec.Code, rec.Header().Get("Location"), zone(wsA), z)
		}
		if rec := mem.do(http.MethodPost, "/data/time-zone", url.Values{"time_zone": {"UTC"}}); rec.Code != http.StatusForbidden || zone(wsA) != z {
			t.Errorf("%s: a member's time zone change got %d, stored %q, want 403 and %q", d.name, rec.Code, zone(wsA), z)
		}
		if zone(wsB) != bZone {
			t.Errorf("%s: business B's time zone changed to %q", d.name, zone(wsB))
		}
	}
}
