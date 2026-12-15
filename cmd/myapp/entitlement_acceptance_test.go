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

// One complimentary month per mailbox (#730): plus-tags are ignored for
// every domain, dots only for Gmail (googlemail.com is gmail.com). An alias
// of an address that already has its month still registers, on Free; a
// different mailbox is unaffected; the first business keeps its month.
func TestIntroGrantIgnoresEmailAliases(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_entitlement_aliases")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	billingSvc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{})
	ents := services.NewEntitlementService(repository.NewEntitlementRepository(repos))
	entitlement := func(acct domain.Account) domain.Entitlement {
		t.Helper()
		sub, err := billingSvc.Subscription(ctx, acct.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *acct.Workspace
		ws.Subscription = sub
		e, err := ents.For(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// register signs up a business (newAccount fails the test if sign-up
	// itself fails) and reports its grants and what it has now.
	register := func(email string, wantGrants int, wantTier domain.Tier) domain.Account {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM entitlement_grants WHERE workspace_id = $1`, acct.Workspace.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if e := entitlement(acct); n != wantGrants || e.Tier != wantTier {
			t.Errorf("%s: %d grants and %s, want %d and %s", email, n, e.Tier, wantGrants, wantTier)
		}
		return acct
	}

	holder := register("jane.doe+shop@gmail.com", 1, domain.TierIntelligent)
	register("janedoe@googlemail.com", 0, domain.TierFree)
	register("J.A.N.E.D.O.E@gmail.com", 0, domain.TierFree)
	register("janedoe+again@gmail.com", 0, domain.TierFree)
	// Other domains: the tag is ignored, dots are not.
	register("sam@example.test", 1, domain.TierIntelligent)
	register("Sam+promo@example.test", 0, domain.TierFree)
	register("jane.doe@yahoo.test", 1, domain.TierIntelligent)
	register("janedoe@yahoo.test", 1, domain.TierIntelligent)
	// A different person at a different mailbox is unaffected.
	register("janet.doe@gmail.com", 1, domain.TierIntelligent)
	register("jane.doe@example.test", 1, domain.TierIntelligent)

	// The first business still has its month, untouched by the aliases.
	if e := entitlement(holder); e.Tier != domain.TierIntelligent || e.Source != domain.SourceIntro {
		t.Fatalf("the business that held the month lost it: %+v", e)
	}
	var grants int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM entitlement_grants WHERE workspace_id = $1`, holder.Workspace.ID).Scan(&grants); err != nil || grants != 1 {
		t.Fatalf("holder has %d grants (%v), want 1", grants, err)
	}
}

// Roles never decide the entitlement (#730). The business's grant and plan
// decide what its paid routes answer, the same for the owner, an admin and
// a member; a member cannot change the plan, orders, checkout or billing
// portal, and nobody can change a grant through the app.
func TestEntitlementDoesNotDependOnRole(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_entitlement_roles")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "roles-owner@example.test")
	ws := owner.Workspace.ID
	join := func(email, role string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role); err != nil {
			t.Fatal(err)
		}
		return u
	}
	admin := join("roles-admin@example.test", domain.RoleAdmin)
	member := join("roles-member@example.test", domain.RoleMember)

	sessions := 0
	login := func(userID int) string {
		t.Helper()
		sessions++
		token := strings.Repeat("r", 40) + strconv.Itoa(1000+sessions)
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
	sessionsByRole := map[string]string{
		"owner": login(owner.User.ID), "admin": login(admin.ID), "member": login(member.ID),
	}
	// allAsk checks that every role gets the same answer.
	allAsk := func(when string, want int) {
		t.Helper()
		for _, role := range []string{"owner", "admin", "member"} {
			if code, res := ask(sessionsByRole[role]); code != want || (want == http.StatusPaymentRequired && res.Kind != assistant.KindDenied) {
				t.Errorf("%s, %s: Aum answered %d %+v, want %d", when, role, code, res, want)
			}
		}
	}
	const (
		subscription = `SELECT COALESCE(jsonb_agg(to_jsonb(s) - 'updated_at'), '[]'::jsonb)::text FROM subscriptions s WHERE workspace_id = $1`
		grantRows    = `SELECT COALESCE(jsonb_agg(to_jsonb(g) ORDER BY id), '[]'::jsonb)::text FROM entitlement_grants g`
		planOrders   = `SELECT count(*) FROM plan_orders`
	)
	text := func(sql string, args ...any) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// During the first month the business has Intelligent, so every role
	// gets Aum: the answer is the business's, not the person's.
	allAsk("first month", http.StatusOK)

	// A member cannot change the plan.
	subBefore, grantsBefore := text(subscription, ws), text(grantRows)
	memberTries := []struct {
		path string
		form url.Values
	}{
		{"/billing/order", url.Values{"plan": {"standard"}, "locations": {"1"}, "contact_name": {"Mia Member"}, "contact_phone": {"555-0100"}}},
		{"/billing/checkout", url.Values{"plan": {"standard"}}},
		{"/billing/portal", nil},
		{"/billing/order/cancel", url.Values{"id": {"1"}}},
	}
	attempt := func(role string) {
		t.Helper()
		for _, c := range memberTries {
			rec := send(sessionsByRole[role], http.MethodPost, c.path, "application/x-www-form-urlencoded", c.form.Encode())
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/billing?err=forbidden" {
				t.Errorf("%s POST %s: %d %q, want a redirect to /billing?err=forbidden", role, c.path, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
	attempt("member")
	// Nothing in the app writes a grant: the month is as it was.
	if got := text(subscription, ws); got != subBefore {
		t.Errorf("a member's attempts changed the subscription:\nbefore %s\nafter  %s", subBefore, got)
	}
	if got := text(grantRows); got != grantsBefore {
		t.Errorf("a member's attempts changed the grants:\nbefore %s\nafter  %s", grantsBefore, got)
	}
	var orders int
	if err := pool.QueryRow(ctx, planOrders).Scan(&orders); err != nil || orders != 0 {
		t.Errorf("a member's attempts left %d plan orders (%v)", orders, err)
	}

	// The month ends: every role is refused the same way, so being the
	// owner or an admin does not unlock Aum on Free.
	if _, err := pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	allAsk("after the month", http.StatusPaymentRequired)
	attempt("member")
	if got := text(subscription, ws); got != subBefore {
		t.Errorf("after the month a member's attempts changed the subscription:\nbefore %s\nafter  %s", subBefore, got)
	}

	// The business upgrades (here set directly, as a webhook or staff
	// activation would): every role, the member included, gets Aum again.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'standard' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	allAsk("on a paid plan", http.StatusOK)
}
