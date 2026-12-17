package main

// Aum's multi-step objectives over HTTP against a real database (#641):
// submit a plan, watch it work up to a step that needs a person, approve it,
// see it finish with real drafts, and stay inside the session's business.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestAumObjectivesOverHTTP(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_objectives_http")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@objectives.example")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "owner@elsewhere-objectives.example")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	products := services.NewProductService(repository.NewProductRepository(repos))
	tea, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: "GT", Name: "Green tea", Unit: "each",
		Price: 4.50, Cost: 1.20, StockQuantity: 10, Status: domain.ProductStatusActive}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	drafts := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos), Orders: orders, Products: products}
	registry, err := aumtools.NewRegistry(aumtools.SaleTools(drafts)...)
	if err != nil {
		t.Fatal(err)
	}
	execStore := aumtools.NewPGStore(pool)
	// The business is on Intelligent; the engine and the executor read
	// that from the database before every step, as main wires it.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	plans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}
	exec := &aumtools.Executor{Tools: registry, Store: execStore, Plans: plans}
	engine := &aumtools.Engine{Runner: exec, Tools: registry, Store: aumtools.NewPGObjectives(pool), Roles: execStore, Plans: plans}
	h := &handlers.AumObjectivesHandler{Engine: engine}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /assistant/objectives", h.ServeSubmit)
	mux.HandleFunc("GET /assistant/objectives", h.ServeList)
	mux.HandleFunc("GET /assistant/objectives/summary", h.ServeSummary)
	mux.HandleFunc("GET /assistant/objectives/{id}", h.ServeObjective)
	mux.HandleFunc("GET /assistant/objectives/{id}/{action}", h.ServeObjective)
	mux.HandleFunc("POST /assistant/objectives/{id}/{action}", h.ServeObjective)
	mux.HandleFunc("POST /assistant/objectives/{id}/steps/{ref}/{decision}", h.ServeDecision)

	call := func(acct domain.Account, method, path, key, body string) (int, map[string]any) {
		t.Helper()
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		req = req.WithContext(handlers.WithAccount(req.Context(), acct))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// state returns the objective's status and each step's status.
	state := func(acct domain.Account, id string) (string, map[string]string) {
		t.Helper()
		code, res := call(acct, "GET", "/assistant/objectives/"+id, "", "")
		if code != http.StatusOK {
			t.Fatalf("GET objective: %d %v", code, res)
		}
		steps := map[string]string{}
		for _, raw := range res["tasks"].([]any) {
			task := raw.(map[string]any)
			steps[task["ref"].(string)], _ = task["status"].(string)
		}
		return res["objective"].(map[string]any)["status"].(string), steps
	}
	waitFor := func(acct domain.Account, id, objective, step, want string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			status, steps := state(acct, id)
			if status == objective && (step == "" || steps[step] == want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("after 15s: objective %s, steps %v; wanted %s / %s=%s", status, steps, objective, step, want)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	plan := `{"title":"Prepare a sale for approval","steps":[
		{"ref":"sale","tool":"record_sale","input":{"lines":[{"product_id":` + itoa(tea.ID) + `,"quantity":2}],"payment":"cash"}},
		{"ref":"check","tool":"sale_draft_status","after":["sale"],"input":{"draft_id":{"from":"sale","path":"draft.id"}}},
		{"ref":"approve","approval":true,"after":["check"]},
		{"ref":"recheck","tool":"sale_draft_status","after":["approve","sale"],"input":{"draft_id":{"from":"sale","path":"draft.id"}}}]}`

	code, first := call(owner, "POST", "/assistant/objectives", "objective-http-1", plan)
	if code != http.StatusAccepted {
		t.Fatalf("submit: %d %v", code, first)
	}
	id := itoa(int(first["objective"].(map[string]any)["id"].(float64)))
	waitFor(owner, id, "running", "approve", "awaiting_approval")
	if _, steps := state(owner, id); steps["recheck"] != "pending" || steps["check"] != "succeeded" {
		t.Errorf("steps = %v", steps)
	}

	// The session list (#949) shows it as blocked on the approval, and only
	// to its own business.
	code, listed := call(owner, "GET", "/assistant/objectives?status=blocked", "", "")
	if sessions, _ := listed["sessions"].([]any); code != http.StatusOK || len(sessions) != 1 ||
		sessions[0].(map[string]any)["blocked"] != true || itoa(int(sessions[0].(map[string]any)["id"].(float64))) != id {
		t.Errorf("owner's blocked sessions: %d %v", code, listed)
	}
	code, listed = call(other, "GET", "/assistant/objectives", "", "")
	if sessions, ok := listed["sessions"].([]any); code != http.StatusOK || !ok || len(sessions) != 0 {
		t.Errorf("another business's list: %d %v", code, listed)
	}
	for _, q := range []string{"?status=stopped", "?before=x", "?limit=0"} {
		if code, res := call(owner, "GET", "/assistant/objectives"+q, "", ""); code != http.StatusBadRequest {
			t.Errorf("list %s: %d %v", q, code, res)
		}
	}

	// The same key replays; it does not make a second objective or draft.
	code, again := call(owner, "POST", "/assistant/objectives", "objective-http-1", plan)
	if code != http.StatusOK || again["replayed"] != true {
		t.Errorf("replay: %d %v", code, again)
	}
	if n := count(`SELECT COUNT(*) FROM aum_objectives WHERE workspace_id = $1`, ws); n != 1 {
		t.Errorf("%d objectives, want 1", n)
	}
	if n := count(`SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, ws); n != 1 {
		t.Errorf("%d drafts, want 1", n)
	}

	// Another business sees nothing, and cannot approve or cancel.
	for _, req := range [][3]string{
		{"GET", "/assistant/objectives/" + id, ""},
		{"GET", "/assistant/objectives/" + id + "/trail", ""},
		{"POST", "/assistant/objectives/" + id + "/cancel", ""},
		{"POST", "/assistant/objectives/" + id + "/steps/approve/approve", ""},
	} {
		if code, _ := call(other, req[0], req[1], "", req[2]); code != http.StatusNotFound {
			t.Errorf("%s %s from another business: %d", req[0], req[1], code)
		}
	}
	// Not signed in to a business at all.
	if code, _ := call(domain.Account{User: owner.User}, "GET", "/assistant/objectives/"+id, "", ""); code != http.StatusForbidden {
		t.Errorf("no workspace: %d", code)
	}
	if n := count(`SELECT COUNT(*) FROM aum_objective_events WHERE workspace_id = $1 AND event = 'approved'`, ws); n != 0 {
		t.Errorf("another business approved a step")
	}

	// The owner approves, and the objective finishes.
	if code, res := call(owner, "POST", "/assistant/objectives/"+id+"/steps/approve/approve", "", ""); code != http.StatusOK {
		t.Fatalf("approve: %d %v", code, res)
	}
	waitFor(owner, id, "succeeded", "recheck", "succeeded")

	if n := count(`SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, ws); n != 0 {
		t.Errorf("%d orders recorded without a person confirming", n)
	}
	if n := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key LIKE 'aumobj-%' AND status = 'succeeded' AND verified`, ws); n != 3 {
		t.Errorf("%d verified executions, want 3", n)
	}
	code, trail := call(owner, "GET", "/assistant/objectives/"+id+"/trail", "", "")
	if code != http.StatusOK || len(trail["events"].([]any)) < 8 {
		t.Errorf("trail: %d %v", code, trail)
	}
	code, sum := call(owner, "GET", "/assistant/objectives/summary", "", "")
	if code != http.StatusOK || sum["succeeded"].(float64) != 1 || sum["interventions"].(float64) != 1 {
		t.Errorf("summary: %d %v", code, sum)
	}
	if code, sum := call(other, "GET", "/assistant/objectives/summary", "", ""); code != http.StatusOK || sum["total"].(float64) != 0 {
		t.Errorf("the other business's summary: %d %v", code, sum)
	}

	// A plan that cannot run, a missing key, and a cancel.
	cycle := `{"title":"Loop","steps":[{"ref":"a","tool":"sale_draft_status","after":["b"]},{"ref":"b","tool":"sale_draft_status","after":["a"]}]}`
	if code, res := call(owner, "POST", "/assistant/objectives", "objective-http-2", cycle); code != http.StatusBadRequest || res["error"] == nil {
		t.Errorf("cycle: %d %v", code, res)
	}
	if code, _ := call(owner, "POST", "/assistant/objectives", "", plan); code != http.StatusBadRequest {
		t.Errorf("no key: %d", code)
	}
	if code, _ := call(owner, "POST", "/assistant/objectives", "objective-http-1", strings.Replace(plan, "Prepare", "Change", 1)); code != http.StatusConflict {
		t.Errorf("same key, other plan: %d", code)
	}
	gated := `{"title":"Wait","steps":[{"ref":"ok","approval":true}]}`
	code, w := call(owner, "POST", "/assistant/objectives", "objective-http-3", gated)
	if code != http.StatusAccepted {
		t.Fatalf("gated: %d %v", code, w)
	}
	wid := itoa(int(w["objective"].(map[string]any)["id"].(float64)))
	waitFor(owner, wid, "running", "ok", "awaiting_approval")
	if code, res := call(owner, "POST", "/assistant/objectives/"+wid+"/cancel", "", ""); code != http.StatusOK ||
		res["objective"].(map[string]any)["status"] != "cancelled" {
		t.Errorf("cancel: %d %v", code, res)
	}
	if code, _ := call(owner, "POST", "/assistant/objectives/"+wid+"/steps/ok/approve", "", ""); code != http.StatusConflict {
		t.Errorf("approving a cancelled objective: %d", code)
	}

	// Pause and resume (#953): another business cannot, the owner can, a
	// paused session can be cancelled, and a finished one cannot be paused.
	code, held := call(owner, "POST", "/assistant/objectives", "objective-http-3b", gated)
	if code != http.StatusAccepted {
		t.Fatalf("second gated: %d %v", code, held)
	}
	hid := itoa(int(held["objective"].(map[string]any)["id"].(float64)))
	waitFor(owner, hid, "running", "ok", "awaiting_approval")
	for _, action := range []string{"pause", "resume"} {
		if code, _ := call(other, "POST", "/assistant/objectives/"+hid+"/"+action, "", ""); code != http.StatusNotFound {
			t.Errorf("%s from another business: %d", action, code)
		}
	}
	if code, res := call(owner, "POST", "/assistant/objectives/"+hid+"/pause", "", ""); code != http.StatusOK ||
		res["objective"].(map[string]any)["status"] != "paused" {
		t.Errorf("pause: %d %v", code, res)
	}
	if code, res := call(owner, "POST", "/assistant/objectives/"+hid+"/resume", "", ""); code != http.StatusOK ||
		res["objective"].(map[string]any)["status"] != "running" {
		t.Errorf("resume: %d %v", code, res)
	}
	if code, _ := call(owner, "POST", "/assistant/objectives/"+hid+"/pause", "", ""); code != http.StatusOK {
		t.Errorf("pause again: %d", code)
	}
	if code, res := call(owner, "POST", "/assistant/objectives/"+hid+"/cancel", "", ""); code != http.StatusOK ||
		res["objective"].(map[string]any)["status"] != "cancelled" {
		t.Errorf("cancel while paused: %d %v", code, res)
	}
	if code, _ := call(owner, "POST", "/assistant/objectives/"+hid+"/pause", "", ""); code != http.StatusConflict {
		t.Errorf("pausing a cancelled session: %d", code)
	}

	// The plan ends while a step waits for approval. Approving it later
	// runs nothing: the plan is checked when the step runs, not only when
	// the objective was submitted.
	code, d := call(owner, "POST", "/assistant/objectives", "objective-http-4", plan)
	if code != http.StatusAccepted {
		t.Fatalf("submit before downgrade: %d %v", code, d)
	}
	did := itoa(int(d["objective"].(map[string]any)["id"].(float64)))
	waitFor(owner, did, "running", "approve", "awaiting_approval")
	// The plan is cancelled and any complimentary month is over.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'canceled' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM entitlement_grants WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	if allowed, err := plans.AllowsAum(ctx, ws); err != nil || allowed {
		t.Fatalf("after cancelling, AllowsAum = %v, %v", allowed, err)
	}
	if code, res := call(owner, "POST", "/assistant/objectives/"+did+"/steps/approve/approve", "", ""); code != http.StatusOK {
		t.Fatalf("approve after downgrade: %d %v", code, res)
	}
	waitFor(owner, did, "failed", "recheck", "failed")
	if n := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key = $2`, ws, "aumobj-"+did+"-recheck"); n != 0 {
		t.Errorf("the step after approval ran %d times for a business whose plan ended", n)
	}
	engine.Wait()
}
