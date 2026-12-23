package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/export"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestPricingChecks covers the three pricing checks (#386): the scenario
// is copied when the checks start, the steps run in order, a tried price
// stays separate from the plan price until the plan update is confirmed,
// retries save once, and only this workspace's owners and admins reach it.
func TestPricingChecks(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pricing_checks")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "pricing-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "pricing-neighbor@example.test")
	ws := owner.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "clerk@pricing.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	handler := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	logins := 0
	login := func(userID int) *browser {
		t.Helper()
		logins++
		token := strings.Repeat("p", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: handler, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, clerk, other := login(owner.User.ID), login(member.ID), login(neighbor.User.ID)

	count := func(where string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pricing_checks WHERE `+where, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	start := func(b *browser, token, price, cost, fixed, units string) (int, *http.Response) {
		t.Helper()
		rec := b.do(http.MethodPost, "/pricing-checks", url.Values{"token": {token}, "label": {"Large coffee"},
			"price": {price}, "cost": {cost}, "fixed": {fixed}, "units": {units}})
		id, _ := strconv.Atoi(strings.TrimPrefix(rec.Header().Get("Location"), "/pricing-checks/"))
		return id, rec.Result()
	}
	step := func(b *browser, id int, form url.Values) *http.Response {
		t.Helper()
		return b.do(http.MethodPost, "/pricing-checks/"+strconv.Itoa(id), form).Result()
	}
	row := func(id int) (price, test, plan int64, decision string) {
		t.Helper()
		var tp *int64
		var d *string
		if err := pool.QueryRow(ctx, `SELECT price_cents, test_price_cents, plan_price_cents, decision FROM pricing_checks WHERE id = $1`, id).
			Scan(&price, &tp, &plan, &d); err != nil {
			t.Fatal(err)
		}
		if tp != nil {
			test = *tp
		}
		if d != nil {
			decision = *d
		}
		return
	}

	t.Run("members cannot use it", func(t *testing.T) {
		if rec := clerk.do(http.MethodGet, "/pricing-checks", nil); rec.Code != http.StatusForbidden {
			t.Errorf("GET: %d, want 403", rec.Code)
		}
		if _, res := start(clerk, "m1", "12.50", "7.25", "1500", "400"); res.StatusCode != http.StatusForbidden {
			t.Errorf("POST: %d, want 403", res.StatusCode)
		}
		if count("workspace_id = $1", ws) != 0 {
			t.Error("a refused start must save nothing")
		}
	})

	t.Run("invalid inputs are rejected and kept on the form", func(t *testing.T) {
		for name, in := range map[string][4]string{
			"zero price":       {"0", "7.25", "1500", "400"},
			"three decimals":   {"12.505", "7.25", "1500", "400"},
			"negative cost":    {"12.50", "-1", "1500", "400"},
			"words":            {"12.50", "7.25", "lots", "400"},
			"zero units":       {"12.50", "7.25", "1500", "0"},
			"fractional units": {"12.50", "7.25", "1500", "2.5"},
		} {
			rec := office.do(http.MethodPost, "/pricing-checks", url.Values{"token": {"bad-" + name}, "price": {in[0]}, "cost": {in[1]}, "fixed": {in[2]}, "units": {in[3]}})
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `role="alert"`) {
				t.Errorf("%s: %d, want 400 with an alert", name, rec.Code)
			}
		}
		if count("workspace_id = $1", ws) != 0 {
			t.Error("invalid input must save nothing")
		}
	})

	var id int
	t.Run("start snapshots the scenario once per form", func(t *testing.T) {
		var res *http.Response
		id, res = start(office, "s1", "12.50", "7.25", "1500", "400")
		if res.StatusCode != http.StatusSeeOther || id == 0 {
			t.Fatalf("start: %d", res.StatusCode)
		}
		if again, _ := start(office, "s1", "99", "1", "1", "1"); again != id || count("workspace_id = $1", ws) != 1 {
			t.Errorf("a retried form made checks %d and %d", id, again)
		}
		if p, _, plan, _ := row(id); p != 1250 || plan != 1250 {
			t.Errorf("snapshot price %d plan %d, want 1250", p, plan)
		}
		page := office.page("/pricing-checks/" + strconv.Itoa(id))
		for _, want := range []string{"$5.25", "286 units", ">75%<", ">125%<", "$600.00", "Covers break-even"} {
			if !strings.Contains(page, want) {
				t.Errorf("detail page misses %q", want)
			}
		}
	})

	t.Run("steps run in order", func(t *testing.T) {
		if res := step(office, id, url.Values{"action": {"test"}, "test_price": {"13"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("test before costs: %d, want 409", res.StatusCode)
		}
		if res := step(office, id, url.Values{"action": {"compare"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("compare before test: %d, want 409", res.StatusCode)
		}
		if res := step(office, id, url.Values{"action": {"decide"}, "decision": {"keep"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("decide before compare: %d, want 409", res.StatusCode)
		}
		if _, test, _, decision := row(id); test != 0 || decision != "" {
			t.Error("refused steps must save nothing")
		}
	})

	t.Run("a tried price is exploration until saved, and never moves the plan", func(t *testing.T) {
		if res := step(office, id, url.Values{"action": {"verify"}, "note": {"Supplier quote"}}); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("verify: %d", res.StatusCode)
		}
		step(office, id, url.Values{"action": {"verify"}}) // a repeat keeps the first time
		page := office.page("/pricing-checks/" + strconv.Itoa(id) + "?try=8")
		if !strings.Contains(page, "Preview only") || !strings.Contains(page, "$0.75") {
			t.Error("the preview should show the tried price's contribution")
		}
		if _, test, _, _ := row(id); test != 0 {
			t.Error("previewing must not save")
		}
		if rec := office.do(http.MethodGet, "/pricing-checks/"+strconv.Itoa(id)+"?try=abc", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("a bad preview price: %d, want 400", rec.Code)
		}
		if res := step(office, id, url.Values{"action": {"test"}, "test_price": {"0"}}); res.StatusCode != http.StatusBadRequest {
			t.Errorf("a zero test price: %d, want 400", res.StatusCode)
		}
		if res := step(office, id, url.Values{"action": {"test"}, "test_price": {"13.99"}}); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("save test price: %d", res.StatusCode)
		}
		if p, test, plan, _ := row(id); p != 1250 || test != 1399 || plan != 1250 {
			t.Errorf("snapshot %d test %d plan %d, want 1250/1399/1250", p, test, plan)
		}
	})

	t.Run("a loss price is explained", func(t *testing.T) {
		page := office.page("/pricing-checks/" + strconv.Itoa(id) + "?try=7")
		if !strings.Contains(page, "every sale loses $0.25") || !strings.Contains(page, "Not reachable") {
			t.Error("a price below cost should say each sale loses money")
		}
	})

	t.Run("decide, then confirm the plan update", func(t *testing.T) {
		if res := step(office, id, url.Values{"action": {"decide"}, "decision": {"change"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("decide before comparing: %d, want 409", res.StatusCode)
		}
		step(office, id, url.Values{"action": {"compare"}})
		if res := step(office, id, url.Values{"action": {"decide"}, "decision": {"maybe"}}); res.StatusCode != http.StatusBadRequest {
			t.Errorf("unknown decision: %d, want 400", res.StatusCode)
		}
		if res := step(office, id, url.Values{"action": {"decide"}, "decision": {"change"}, "note": {"Competitors charge more"}}); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("decide: %d", res.StatusCode)
		}
		if res := step(office, id, url.Values{"action": {"decide"}, "decision": {"keep"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("second decision: %d, want 409", res.StatusCode)
		}
		if _, _, plan, decision := row(id); plan != 1250 || decision != "change" {
			t.Fatalf("deciding must not move the plan: plan %d decision %q", plan, decision)
		}
		if res := step(office, id, url.Values{"action": {"update_plan"}}); res.StatusCode != http.StatusBadRequest {
			t.Errorf("update without confirmation: %d, want 400", res.StatusCode)
		}
		if _, _, plan, _ := row(id); plan != 1250 {
			t.Fatal("an unconfirmed update changed the plan")
		}
		if res := step(office, id, url.Values{"action": {"test"}, "test_price": {"20"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("editing the test price after deciding: %d, want 409", res.StatusCode)
		}
		for range 2 { // a retry changes nothing more
			if res := step(office, id, url.Values{"action": {"update_plan"}, "confirm": {"yes"}}); res.StatusCode != http.StatusSeeOther {
				t.Fatalf("confirmed update: %d", res.StatusCode)
			}
		}
		if p, _, plan, _ := row(id); p != 1250 || plan != 1399 {
			t.Errorf("snapshot %d plan %d, want 1250 kept and plan 1399", p, plan)
		}
		if !strings.Contains(office.page("/pricing-checks"), "Change to the tested price") {
			t.Error("the list should show the recorded decision")
		}
	})

	t.Run("long notes with accents are cut by character", func(t *testing.T) {
		fresh, _ := start(office, "s4", "10", "4", "100", "10")
		note := "a" + strings.Repeat("é", 400) // 801 bytes: a byte cut at 300 would split an accent
		if res := step(office, fresh, url.Values{"action": {"verify"}, "note": {note}}); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("verify with a long accented note: %d", res.StatusCode)
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT char_length(costs_note) FROM pricing_checks WHERE id = $1`, fresh).Scan(&n); err != nil || n != 300 {
			t.Errorf("note length %d (%v), want 300", n, err)
		}
	})

	t.Run("revenue that would overflow is refused", func(t *testing.T) {
		before := count("workspace_id = $1", ws)
		if _, res := start(office, "s5", "1000000", "999999.99", "1000000000", "1"); res.StatusCode != http.StatusBadRequest {
			t.Errorf("overflowing scenario: %d, want 400", res.StatusCode)
		}
		if count("workspace_id = $1", ws) != before {
			t.Error("a refused scenario was saved")
		}
	})

	t.Run("the link is for people who can open the page", func(t *testing.T) {
		if strings.Contains(clerk.page("/products"), "/pricing-checks") {
			t.Error("members should not see the Pricing checks link")
		}
		if !strings.Contains(office.page("/products"), "/pricing-checks") {
			t.Error("owners should see the Pricing checks link")
		}
	})

	t.Run("update_plan is refused unless the decision was to change", func(t *testing.T) {
		keep, _ := start(office, "s2", "10", "4", "100", "10")
		step(office, keep, url.Values{"action": {"verify"}})
		step(office, keep, url.Values{"action": {"test"}, "test_price": {"11"}})
		step(office, keep, url.Values{"action": {"compare"}})
		step(office, keep, url.Values{"action": {"decide"}, "decision": {"keep"}})
		if res := step(office, keep, url.Values{"action": {"update_plan"}, "confirm": {"yes"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("update after keep: %d, want 409", res.StatusCode)
		}
		if _, _, plan, _ := row(keep); plan != 1000 {
			t.Errorf("plan %d, want 1000", plan)
		}
	})

	t.Run("another workspace sees and changes nothing", func(t *testing.T) {
		path := "/pricing-checks/" + strconv.Itoa(id)
		if rec := other.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET: %d, want 404", rec.Code)
		}
		fresh, _ := start(office, "s3", "10", "4", "100", "10")
		if res := step(other, fresh, url.Values{"action": {"verify"}}); res.StatusCode != http.StatusNotFound {
			t.Errorf("POST: %d, want 404", res.StatusCode)
		}
		var verified *time.Time
		if err := pool.QueryRow(ctx, `SELECT costs_verified_at FROM pricing_checks WHERE id = $1`, fresh).Scan(&verified); err != nil || verified != nil {
			t.Errorf("a neighbour verified our costs: %v %v", verified, err)
		}
		if strings.Contains(other.page("/pricing-checks"), "/pricing-checks/"+strconv.Itoa(id)) {
			t.Error("the list leaked another workspace's checks")
		}
		// A neighbour reusing our start token makes their own checks.
		theirs, _ := start(other, "s1", "5", "2", "50", "10")
		if theirs == 0 || theirs == id {
			t.Errorf("neighbour start with the same token: %d", theirs)
		}
	})

	t.Run("the workspace export includes this workspace's checks only", func(t *testing.T) {
		tables, err := repository.ExportWorkspace(ctx, repository.New(pool), ws, export.Access{})
		if err != nil {
			t.Fatal(err)
		}
		for _, tb := range tables {
			if tb.Name != "pricing_checks" {
				continue
			}
			if len(tb.Rows) != count("workspace_id = $1", ws) || len(tb.Rows) == 0 {
				t.Errorf("%d exported rows, want %d", len(tb.Rows), count("workspace_id = $1", ws))
			}
			for _, row := range tb.Rows {
				if row[1] == "pricing-neighbor@example.test" {
					t.Error("export leaked another workspace's check")
				}
			}
			return
		}
		t.Error("pricing_checks is missing from the export")
	})
}
