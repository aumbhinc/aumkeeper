package main

// Step evidence over HTTP (#918): GET /assistant/objectives/{id} shows what
// each step checked to the person who asked and to the owner, shows a step
// that checked nothing as unverified, and shows nothing to another business
// or to a member who did not ask.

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

func TestAumStepEvidenceOverHTTP(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_step_evidence_http")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@evidence.example")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "owner@elsewhere-evidence.example")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	// A member of the same business, who did not ask for the objective.
	accounts := repository.NewAccountRepository(repos)
	mu, err := accounts.UpsertUser(ctx, "member@evidence.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, mu.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: mu, Workspace: owner.Workspace, Role: domain.RoleMember}

	products := services.NewProductService(repository.NewProductRepository(repos))
	low, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: "LOW", Name: "Honey jar", Unit: "each",
		Price: 5, Cost: 2, StockQuantity: 1, ReorderLevel: 4, Status: domain.ProductStatusActive}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	// quiet is a read tool that reports nothing it checked.
	quiet := aumtools.Tool{Name: "quiet_read", Tier: aumtools.TierRead, Rerunnable: true,
		Authorize: func(context.Context, aumtools.Actor) error { return nil },
		Run: func(context.Context, aumtools.Actor, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"ok":true}`), nil
		}}
	registry, err := aumtools.NewRegistry(append(aumtools.StockTools(products), quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	execStore := aumtools.NewPGStore(pool)
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	plans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}
	engine := &aumtools.Engine{Runner: &aumtools.Executor{Tools: registry, Store: execStore, Plans: plans}, Tools: registry,
		Store: aumtools.NewPGObjectives(pool), Roles: execStore, Plans: plans}
	h := &handlers.AumObjectivesHandler{Engine: engine}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /assistant/objectives", h.ServeSubmit)
	mux.HandleFunc("GET /assistant/objectives/{id}", h.ServeObjective)
	mux.HandleFunc("GET /assistant/objectives/{id}/{action}", h.ServeObjective)

	call := func(acct domain.Account, method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "evidence-http-1")
		}
		req = req.WithContext(handlers.WithAccount(req.Context(), acct))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, res := call(owner, "POST", "/assistant/objectives", `{"title":"Check stock","steps":[
		{"ref":"stock","tool":"reorder_list"},{"ref":"quiet","tool":"quiet_read"}]}`)
	if code != http.StatusAccepted {
		t.Fatalf("submit: %d %v", code, res)
	}
	id := itoa(int(res["objective"].(map[string]any)["id"].(float64)))
	var steps map[string]map[string]any
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, res = call(owner, "GET", "/assistant/objectives/"+id, "")
		if code != http.StatusOK {
			t.Fatalf("GET: %d %v", code, res)
		}
		steps = map[string]map[string]any{}
		for _, raw := range res["tasks"].([]any) {
			task := raw.(map[string]any)
			steps[task["ref"].(string)] = task
		}
		if res["objective"].(map[string]any)["status"] == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 15s: %v", res)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// The stock step shows what it compared and the product it found.
	stock := steps["stock"]
	ev, _ := stock["evidence"].([]any)
	if stock["verified"] != true || stock["verification"] != "verified" || len(ev) == 0 {
		t.Fatalf("stock step = %v", stock)
	}
	first := ev[0].(map[string]any)
	if !strings.Contains(first["check"].(string), "reorder level") || !strings.HasPrefix(first["observed"].(string), "1 ") {
		t.Errorf("stock evidence = %v", first)
	}
	if src, _ := first["sources"].([]any); len(src) != 1 || src[0] != "product:"+itoa(low.ID) {
		t.Errorf("stock sources = %v", first["sources"])
	}
	// The step that reported nothing ran, and is not shown as verified.
	q := steps["quiet"]
	if q["status"] != "succeeded" || q["verified"] != false || q["verification"] != "nothing_verified" {
		t.Errorf("quiet step = %v", q)
	}
	if e, ok := q["evidence"].([]any); !ok || len(e) != 0 {
		t.Errorf("quiet evidence = %v", q["evidence"])
	}
	// The trail carries the evidence too.
	code, trail := call(owner, "GET", "/assistant/objectives/"+id+"/trail", "")
	if code != http.StatusOK || !strings.Contains(jsonString(t, trail), `"product:`+itoa(low.ID)+`"`) {
		t.Errorf("trail: %d %v", code, trail)
	}

	// Another business and a member who did not ask see nothing of it.
	for name, acct := range map[string]domain.Account{"another business": other, "a member who did not ask": member} {
		for _, path := range []string{"/assistant/objectives/" + id, "/assistant/objectives/" + id + "/trail"} {
			code, body := call(acct, "GET", path, "")
			if code != http.StatusNotFound || strings.Contains(jsonString(t, body), "product:") {
				t.Errorf("%s GET %s: %d %v", name, path, code, body)
			}
		}
	}
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
