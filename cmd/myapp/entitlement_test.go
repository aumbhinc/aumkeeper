package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Free forever with the first month of Intelligent included (#730):
// granted by the database at registration, once per workspace, owner and
// email; enforced on the server for Aum; expiry returns the business to
// Free without charging anything or blocking its manual work; a plan
// restores Intelligent; one business's grant never applies to another.
func TestFreeForeverWithIntelligentFirstMonth(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	old := newAssistantModel
	newAssistantModel = func() assistant.Interpreter { return scriptedModel{} }
	t.Cleanup(func() { newAssistantModel = old })
	// Field drafting (#761) is gated like the rest of Aum. The stub counts
	// calls, so a refusal is shown to stop before the model.
	t.Setenv("AUM_GUIDE", "")
	guide := new(countingGuide)
	oldGuide := newGuideModel
	newGuideModel = func() handlers.GuideModel { return guide }
	t.Cleanup(func() { newGuideModel = oldGuide })

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_entitlements")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	sessions := 0
	login := func(userID int) string {
		t.Helper()
		sessions++
		token := strings.Repeat("e", 40) + strconv.Itoa(730+sessions)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	send := func(session, method, path, contentType, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: session})
		if method == http.MethodPost {
			req.Header.Set("Content-Type", contentType)
			req.Header.Set("Origin", "https://app.test")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	ask := func(session string) (int, assistant.Result) {
		t.Helper()
		rec := send(session, http.MethodPost, "/assistant/command", "application/json", `{"text":"hello"}`)
		var res assistant.Result
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		return rec.Code, res
	}
	// draft asks Aum to draft a field; it reports the status, the refusal
	// (if any) and whether the model was called.
	draft := func(session string) (int, assistant.Result, bool) {
		t.Helper()
		before := guide.calls
		rec := send(session, http.MethodPost, "/assistant/guide", "application/json", `{"question":"Field: Note.","draft":true}`)
		var res assistant.Result
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		return rec.Code, res, guide.calls != before
	}
	// offer reports what the dashboard tells Aum's script: data-ai is the
	// value ask-aum.js reads to decide whether to offer field drafting.
	offer := func(session string) string {
		t.Helper()
		rec := send(session, http.MethodGet, "/dashboard", "", "")
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Count(body, "ask-aum.js") != 1 {
			t.Fatalf("dashboard: %d, ask-aum.js %d times", rec.Code, strings.Count(body, "ask-aum.js"))
		}
		for _, v := range []string{"true", "false"} {
			if strings.Contains(body, `data-mode="workspace" data-ai="`+v+`"`) {
				return v
			}
		}
		t.Fatal("dashboard has no workspace data-ai attribute")
		return ""
	}
	grant := func(wsID int) (g domain.IntroGrant, n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM entitlement_grants WHERE workspace_id = $1`, wsID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		g, err := repository.NewEntitlementRepository(repository.New(pool)).IntroGrant(ctx, wsID)
		if err != nil {
			t.Fatal(err)
		}
		return g, n
	}

	// Registration grants exactly one calendar month, in UTC.
	owner := newAccount(t, ctx, pool, "ent-owner@example.test")
	ws := owner.Workspace
	g, n := grant(ws.ID)
	if n != 1 || !g.StartsAt.Equal(ws.CreatedAt) || !g.EndsAt.Equal(domain.IntroEnds(ws.CreatedAt)) {
		t.Fatalf("registration grant: %d rows %+v, created %s, want end %s", n, g, ws.CreatedAt, domain.IntroEnds(ws.CreatedAt))
	}
	// The database's month matches Go's on a month-end boundary.
	var dbEnd time.Time
	start := time.Date(2027, 1, 31, 10, 0, 0, 0, time.UTC)
	if err := pool.QueryRow(ctx, `SELECT intelligent_intro_ends($1)`, start).Scan(&dbEnd); err != nil || !dbEnd.Equal(domain.IntroEnds(start)) {
		t.Fatalf("database month end %s, Go %s (%v)", dbEnd, domain.IntroEnds(start), err)
	}

	ownerSession := login(owner.User.ID)
	if code, res := ask(ownerSession); code != http.StatusOK {
		t.Fatalf("first month: Aum answered %d %+v", code, res)
	}
	if code, _, called := draft(ownerSession); code != http.StatusOK || !called {
		t.Fatalf("first month: drafting answered %d, model called %t", code, called)
	}
	if got := offer(ownerSession); got != "true" {
		t.Fatalf("first month: page offers drafting data-ai=%s, want true", got)
	}
	// Drafting needs a signed-in workspace: no session never reaches the model.
	if code, _, called := draft(""); code == http.StatusOK || called {
		t.Fatalf("signed out: drafting answered %d, model called %t", code, called)
	}

	// Another business, already past its month, gets nothing from the
	// first one's grant (tenant isolation).
	other := newAccount(t, ctx, pool, "ent-other@example.test")
	pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second' WHERE workspace_id = $1`, other.Workspace.ID)
	otherSession := login(other.User.ID)
	if code, res := ask(otherSession); code != http.StatusPaymentRequired || res.Kind != assistant.KindDenied {
		t.Fatalf("other business after its month: %d %+v", code, res)
	}
	if code, res, called := draft(otherSession); code != http.StatusPaymentRequired || res.Kind != assistant.KindDenied || called {
		t.Fatalf("other business after its month: drafting %d %+v, model called %t", code, res, called)
	}
	if got := offer(otherSession); got != "false" {
		t.Fatalf("Free past its month: page offers drafting data-ai=%s, want false (#761)", got)
	}
	if got := offer(ownerSession); got != "true" {
		t.Fatalf("first business lost the offer because of the other: data-ai=%s", got)
	}
	if code, _ := ask(ownerSession); code != http.StatusOK {
		t.Fatalf("first business lost its month because of the other: %d", code)
	}

	// The month ends: back to Free. Aum is refused on the server, manual
	// work keeps saving, and nothing is charged or changed in billing.
	pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second' WHERE workspace_id = $1`, ws.ID)
	pool.Exec(ctx, `UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 minute' WHERE workspace_id = $1`, ws.ID)
	if code, res := ask(ownerSession); code != http.StatusPaymentRequired || res.Kind != assistant.KindDenied || !strings.Contains(res.Message, "Free") {
		t.Fatalf("after the month: %d %+v", code, res)
	}
	if code, res, called := draft(ownerSession); code != http.StatusPaymentRequired || res.Kind != assistant.KindDenied || !strings.Contains(res.Message, "Free") || called {
		t.Fatalf("after the month: drafting %d %+v, model called %t", code, res, called)
	}
	if got := offer(ownerSession); got != "false" {
		t.Fatalf("after the month: page offers drafting data-ai=%s, want false (#761)", got)
	}
	for _, path := range []string{"/assistant/product-photo", "/assistant/invoice-photo"} {
		if rec := send(ownerSession, http.MethodPost, path, "application/json", `{}`); rec.Code != http.StatusPaymentRequired {
			t.Errorf("%s on Free: %d", path, rec.Code)
		}
	}
	form := url.Values{"firstName": {"Ana"}, "lastName": {"Free"}, "role": {"Clerk"}, "email": {"ana@ent.test"}, "phoneNumber": {"555-123-4567"}}
	if rec := send(ownerSession, http.MethodPost, "/addstaff", "application/x-www-form-urlencoded", form.Encode()); strings.Contains(rec.Header().Get("Location"), "plan=ended") {
		t.Fatalf("Free blocked a manual save: %q", rec.Header().Get("Location"))
	}
	var staff int
	pool.QueryRow(ctx, `SELECT count(*) FROM staff WHERE workspace_id = $1`, ws.ID).Scan(&staff)
	var status, plan, customer string
	var orders int
	pool.QueryRow(ctx, `SELECT status, plan, COALESCE(stripe_customer_id, '') FROM subscriptions WHERE workspace_id = $1`, ws.ID).Scan(&status, &plan, &customer)
	pool.QueryRow(ctx, `SELECT count(*) FROM plan_orders WHERE workspace_id = $1`, ws.ID).Scan(&orders)
	if staff != 1 || status != domain.SubTrialing || plan != "trial" || customer != "" || orders != 0 {
		t.Fatalf("expiry must charge and change nothing: staff=%d status=%s plan=%s customer=%q orders=%d", staff, status, plan, customer, orders)
	}

	// Upgrading restores Aum: the legacy Standard plan and Intelligent.
	for _, p := range []string{domain.PlanStandard, domain.PlanIntelligent} {
		pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = $2 WHERE workspace_id = $1`, ws.ID, p)
		if code, _ := ask(ownerSession); code != http.StatusOK {
			t.Fatalf("%s plan: Aum answered %d", p, code)
		}
		if code, _, called := draft(ownerSession); code != http.StatusOK || !called {
			t.Fatalf("%s plan: drafting answered %d, model called %t", p, code, called)
		}
		if got := offer(ownerSession); got != "true" {
			t.Fatalf("%s plan: page offers drafting data-ai=%s, want true", p, got)
		}
	}
	pool.Exec(ctx, `UPDATE subscriptions SET status = 'canceled' WHERE workspace_id = $1`, ws.ID)
	if code, _ := ask(ownerSession); code != http.StatusPaymentRequired {
		t.Fatalf("canceled plan: Aum answered %d", code)
	}
	if code, _, called := draft(ownerSession); code != http.StatusPaymentRequired || called {
		t.Fatalf("canceled plan: drafting answered %d, model called %t", code, called)
	}
	if got := offer(ownerSession); got != "false" {
		t.Fatalf("canceled plan: page offers drafting data-ai=%s, want false", got)
	}

	// Abuse safeguards. A second business of the same owner gets no month.
	var second int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ('Second', $1) RETURNING id`, owner.User.ID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if _, n := grant(second); n != 0 {
		t.Errorf("second business of the same owner got %d grants", n)
	}
	// Deleting the account and signing up again with the same address
	// gets no second month either.
	again := newAccount(t, ctx, pool, "ent-again@example.test")
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, again.User.ID); err != nil {
		t.Fatal(err)
	}
	reborn := newAccount(t, ctx, pool, "ENT-again@example.test ")
	if _, n := grant(reborn.Workspace.ID); n != 0 {
		t.Errorf("same email signing up again got %d grants", n)
	}
	// The grant outlives the deleted workspace, so deleting it does not
	// free a new month. The business is deleted the way the product does
	// it: a bare DELETE is refused because its audit history is
	// append-only outside a workspace deletion.
	var otherGrant int64
	if err := pool.QueryRow(ctx, `SELECT id FROM entitlement_grants WHERE workspace_id = $1`, other.Workspace.ID).Scan(&otherGrant); err != nil {
		t.Fatal(err)
	}
	if err := repository.DeleteWorkspace(ctx, repository.New(pool), other.Workspace.ID, other.User.Email); err != nil {
		t.Fatal(err)
	}
	var keptWorkspace *int64
	var keptOwner int
	var keptEmail string
	if err := pool.QueryRow(ctx, `SELECT workspace_id, COALESCE(owner_user_id, 0), COALESCE(owner_email_hash, '') FROM entitlement_grants WHERE id = $1`, otherGrant).Scan(&keptWorkspace, &keptOwner, &keptEmail); err != nil {
		t.Fatalf("a deleted workspace's grant must be kept: %v", err)
	}
	if keptWorkspace != nil || keptOwner != other.User.ID || keptEmail == "" {
		t.Errorf("deleted workspace's grant: workspace=%v owner=%d email hash=%q, want unlinked workspace with owner %d and email hash kept", keptWorkspace, keptOwner, keptEmail, other.User.ID)
	}

	// Concurrency: many businesses created at once by one owner still get
	// one month between them.
	racer := newAccount(t, ctx, pool, "ent-racer@example.test")
	pool.Exec(ctx, `DELETE FROM entitlement_grants WHERE owner_user_id = $1`, racer.User.ID)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := pool.Exec(ctx, `INSERT INTO workspaces (name, created_by) VALUES ($1, $2)`, "Race "+strconv.Itoa(i), racer.User.ID); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var racers int
	pool.QueryRow(ctx, `SELECT count(*) FROM entitlement_grants WHERE owner_user_id = $1`, racer.User.ID).Scan(&racers)
	if racers != 1 {
		t.Errorf("concurrent businesses of one owner got %d grants, want 1", racers)
	}
}

// countingGuide stands in for the drafting model and counts its calls.
type countingGuide struct{ calls int }

func (g *countingGuide) Guide(context.Context, string, bool) (string, error) {
	g.calls++
	return "A draft", nil
}
