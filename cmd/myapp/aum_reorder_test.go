package main

// reorder_list through the real executor route against a real database
// (#648): the tool is registered, it returns what the Products page's
// restock view shows, stays inside the signed-in business, hides costs
// from a member (also on replay and status), and changes nothing.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

var pageItem = regexp.MustCompile(`data-id="(\d+)"[^>]*?data-status="([^"]*)"[^>]*?data-low="(1?)" data-out="(1?)"`)

func TestReorderListMatchesProductsPage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_reorder_http")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@reorder.example")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "owner@reorder-b.example")
	other.Role = domain.RoleOwner
	teammate := newAccount(t, ctx, pool, "member@reorder.example")
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, teammate.User.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: teammate.User, Workspace: owner.Workspace, Role: domain.RoleMember}

	svc := services.NewProductService(repository.NewProductRepository(repos))
	add := func(acct domain.Account, sku, name string, stock, level int, cost float64, status string) domain.Product {
		t.Helper()
		p, err := svc.CreateProductAs(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: sku, Name: name, Unit: "each",
			Price: 9, Cost: cost, StockQuantity: stock, ReorderLevel: level, Status: status}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Business A: below level, at level, out of stock with a level, out of
	// stock with no level, fine, untracked (no level) with stock, paused.
	add(owner, "LOW", "Honey jar", 2, 6, 3.10, domain.ProductStatusActive)
	add(owner, "AT", "Jam", 5, 5, 2, domain.ProductStatusActive)
	add(owner, "OUT", "Tea", 0, 4, 1.25, domain.ProductStatusActive)
	add(owner, "OUT0", "Paper cups", 0, 0, 0, domain.ProductStatusActive)
	// The two at 0 were counted: 0 is what is on the shelf (#1650).
	for _, sku := range []string{"OUT", "OUT0"} {
		p, _, err := svc.LookupCode(ctx, owner.Workspace.ID, sku)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AdjustStock(ctx, owner.Workspace.ID, p.ProductID, services.StockChange{Reason: domain.StockCounted}, owner.User); err != nil {
			t.Fatal(err)
		}
	}
	add(owner, "FINE", "Sugar", 40, 5, 1, domain.ProductStatusActive)
	add(owner, "UNTR", "Twine", 12, 0, 1, domain.ProductStatusActive)
	add(owner, "OFF", "Old stock", 0, 5, 1, domain.ProductStatusInactive)
	// Business B has a product that must never reach A.
	add(other, "BLOW", "Secret blend", 1, 9, 7.77, domain.ProductStatusActive)

	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	drafts := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos), Orders: orders, Products: svc}
	registry, err := newAumRegistry(drafts, svc, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(registry.Names(), ","); !strings.Contains(got, aumtools.ToolReorderList) {
		t.Fatalf("registered tools = %s, want reorder_list among them", got)
	}
	// Both businesses are on Intelligent; the executor reads the plan from
	// the database at each run, as main wires it (#911).
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent'`); err != nil {
		t.Fatal(err)
	}
	plans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}
	tools := &handlers.AumToolsHandler{Exec: &aumtools.Executor{Tools: registry, Store: aumtools.NewPGStore(pool), Plans: plans}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /assistant/tools/{tool}", tools.ServeRun)
	mux.HandleFunc("GET /assistant/executions/{key}", tools.ServeExecution)
	call := func(acct domain.Account, method, path, key string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		req = req.WithContext(handlers.WithAccount(req.Context(), acct))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	toolIDs := func(body string) []int {
		t.Helper()
		var res struct {
			Status   string `json:"status"`
			Verified bool   `json:"verified"`
			Output   struct {
				Products []struct {
					ProductID int `json:"product_id"`
				} `json:"products"`
				Total int `json:"total"`
			} `json:"output"`
		}
		if err := json.Unmarshal([]byte(body), &res); err != nil || res.Status != "succeeded" || !res.Verified {
			t.Fatalf("result %s: %v", body, err)
		}
		var ids []int
		for _, p := range res.Output.Products {
			ids = append(ids, p.ProductID)
		}
		if res.Output.Total != len(ids) {
			t.Fatalf("total %d, listed %d", res.Output.Total, len(ids))
		}
		sort.Ints(ids)
		return ids
	}
	snapshot := func() [5]int {
		t.Helper()
		var s [5]int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM orders), (SELECT count(*) FROM stock_movements),
			(SELECT COALESCE(sum(stock_quantity), 0) FROM products), (SELECT count(*) FROM assistant_drafts),
			(SELECT count(*) FROM ledger_entries)`).Scan(&s[0], &s[1], &s[2], &s[3], &s[4]); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()

	// The Products page's restock view, read from the page itself.
	pages := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), svc)
	rec := httptest.NewRecorder()
	asAccount(owner, pages).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("products page: %d", rec.Code)
	}
	var pageIDs []int
	rows := pageItem.FindAllStringSubmatch(rec.Body.String(), -1)
	if len(rows) != 7 {
		t.Fatalf("page rows = %d, want 7 (business A's products only)", len(rows))
	}
	for _, m := range rows {
		if m[2] == "active" && (m[3] != "" || m[4] != "") {
			id := 0
			for _, c := range m[1] {
				id = id*10 + int(c-'0')
			}
			pageIDs = append(pageIDs, id)
		}
	}
	sort.Ints(pageIDs)
	if strings.Contains(rec.Body.String(), "Secret blend") {
		t.Fatal("the page shows another business's product")
	}

	// The tool, as the owner, through the route.
	code, body := call(owner, "POST", "/assistant/tools/reorder_list", "reorder-own-0001")
	if code != http.StatusOK {
		t.Fatalf("owner run = %d %s", code, body)
	}
	got := toolIDs(body)
	if len(got) != 4 || len(got) != len(pageIDs) {
		t.Fatalf("tool %v, page %v: want the same four products", got, pageIDs)
	}
	for i := range got {
		if got[i] != pageIDs[i] {
			t.Fatalf("tool %v, page %v", got, pageIDs)
		}
	}
	if strings.Contains(body, "Secret blend") || strings.Contains(body, "Old stock") || strings.Contains(body, "Twine") {
		t.Fatalf("list has a product that is not A's to restock: %s", body)
	}
	if !strings.Contains(body, `"unit_cost_cents":310`) {
		t.Fatalf("the owner should see costs: %s", body)
	}
	if !strings.Contains(body, `"no_reorder_level":2`) {
		t.Fatalf("untracked products should be counted, not listed: %s", body)
	}

	// Another business gets only its own.
	code, body = call(other, "POST", "/assistant/tools/reorder_list", "reorder-b-00001")
	if code != http.StatusOK || !strings.Contains(body, "Secret blend") || strings.Contains(body, "Honey jar") {
		t.Fatalf("B's run = %d %s", code, body)
	}
	if code, _ := call(other, "GET", "/assistant/executions/reorder-own-0001", ""); code != http.StatusNotFound {
		t.Fatalf("B reading A's request = %d, want 404", code)
	}

	// A member gets the same list and no costs, in the answer, on a
	// replay of the owner's key, and from the owner's stored request.
	code, body = call(member, "POST", "/assistant/tools/reorder_list", "reorder-mem-0001")
	if code != http.StatusOK || strings.Contains(body, "cost") {
		t.Fatalf("member run = %d %s", code, body)
	}
	if ids := toolIDs(body); len(ids) != 4 {
		t.Fatalf("member list = %v", ids)
	}
	for _, c := range []struct{ method, path, key string }{
		{"POST", "/assistant/tools/reorder_list", "reorder-own-0001"},
		{"GET", "/assistant/executions/reorder-own-0001", ""},
	} {
		code, body := call(member, c.method, c.path, c.key)
		if code == http.StatusOK || strings.Contains(body, "cost") || strings.Contains(body, "Honey") {
			t.Fatalf("member %s %s = %d %s: the owner's stored answer must not reach a member", c.method, c.path, code, body)
		}
	}

	// A signed-in person with no business is refused.
	if code, _ := call(domain.Account{User: owner.User}, "POST", "/assistant/tools/reorder_list", "reorder-none-001"); code != http.StatusForbidden {
		t.Fatalf("no business = %d", code)
	}

	// Nothing was ordered, received, posted or drafted; stock is as it was.
	if after := snapshot(); after != before {
		t.Fatalf("data changed by read-only runs: before %v after %v", before, after)
	}
}
