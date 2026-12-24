package main

// Aum's tools over HTTP against a real database (#641): a request runs
// the tool once, leaves a durable record, replays by key, stays inside the
// session's business and person, and the command bar's sale drafts go
// through the same executor.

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
	"aumkeeper/internal/assistant"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type fixedInterpreter struct{ answer string }

func (f fixedInterpreter) Interpret(context.Context, assistant.Input) (json.RawMessage, error) {
	return json.RawMessage(f.answer), nil
}

func TestAumToolsOverHTTP(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_tools_http")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@tools.example")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "owner@elsewhere.example")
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
	// Every business here is on Intelligent; the executor reads the plan
	// from the database at each run, as main wires it (#911).
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent'`); err != nil {
		t.Fatal(err)
	}
	plans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}
	exec := &aumtools.Executor{Tools: registry, Store: aumtools.NewPGStore(pool), Plans: plans}
	tools := &handlers.AumToolsHandler{Exec: exec}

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
		mux := http.NewServeMux()
		mux.HandleFunc("POST /assistant/tools/{tool}", tools.ServeRun)
		mux.HandleFunc("GET /assistant/executions/{key}", tools.ServeExecution)
		mux.HandleFunc("POST /assistant/executions/{key}/{action}", tools.ServeExecution)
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
	sale := `{"lines":[{"product_id":` + itoa(tea.ID) + `,"quantity":2}],"payment":"cash"}`

	t.Run("runs once, records, replays by key", func(t *testing.T) {
		code, first := call(owner, "POST", "/assistant/tools/record_sale", "sale-key-0001", sale)
		if code != 200 || first["status"] != "succeeded" || first["verified"] != true || first["replayed"] != false {
			t.Fatalf("first = %d %v", code, first)
		}
		code, again := call(owner, "POST", "/assistant/tools/record_sale", "sale-key-0001", sale)
		if code != 200 || again["replayed"] != true || again["execution_id"] != first["execution_id"] {
			t.Fatalf("replay = %d %v", code, again)
		}
		if n := count(`SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, ws); n != 1 {
			t.Fatalf("drafts = %d, want 1 (the replay must not save another)", n)
		}
		if n := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND status = 'succeeded'`, ws); n != 1 {
			t.Fatalf("durable records = %d, want 1", n)
		}
		// A draft records nothing for the business.
		if n := count(`SELECT stock_quantity FROM products WHERE id = $1`, tea.ID); n != 10 {
			t.Fatalf("stock = %d, a draft must not take stock", n)
		}
		if code, st := call(owner, "GET", "/assistant/executions/sale-key-0001", "", ""); code != 200 || st["status"] != "succeeded" {
			t.Fatalf("status = %d %v", code, st)
		}
	})

	t.Run("the key is not reusable for something else", func(t *testing.T) {
		code, _ := call(owner, "POST", "/assistant/tools/record_sale", "sale-key-0001",
			`{"lines":[{"product_id":`+itoa(tea.ID)+`,"quantity":5}],"payment":"cash"}`)
		if code != http.StatusConflict {
			t.Fatalf("code = %d, want 409", code)
		}
	})

	t.Run("another business sees nothing and cannot use the catalog", func(t *testing.T) {
		if code, _ := call(other, "GET", "/assistant/executions/sale-key-0001", "", ""); code != http.StatusNotFound {
			t.Fatalf("status code = %d, want 404", code)
		}
		code, res := call(other, "POST", "/assistant/tools/record_sale", "sale-key-0002", sale)
		if code == 200 && res["status"] == "succeeded" {
			t.Fatalf("a business drafted a sale from another's catalog: %v", res)
		}
		if n := count(`SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, other.Workspace.ID); n != 0 {
			t.Fatalf("other business drafts = %d", n)
		}
	})

	t.Run("refuses bad requests", func(t *testing.T) {
		if code, _ := call(owner, "POST", "/assistant/tools/nope", "sale-key-0003", `{}`); code != http.StatusNotFound {
			t.Fatalf("unknown tool = %d", code)
		}
		if code, _ := call(owner, "POST", "/assistant/tools/record_sale", "short", sale); code != http.StatusBadRequest {
			t.Fatalf("bad key = %d", code)
		}
		if _, res := call(owner, "POST", "/assistant/tools/record_sale", "sale-key-0004", `{"lines":[],"x":1}`); res["status"] == "succeeded" {
			t.Fatalf("unknown field accepted: %v", res)
		}
		if code, _ := call(domain.Account{User: owner.User}, "POST", "/assistant/tools/record_sale", "sale-key-0005", sale); code != http.StatusForbidden {
			t.Fatalf("no business = %d", code)
		}
	})

	t.Run("a key collision between members does not loop or reveal", func(t *testing.T) {
		colleague := newAccount(t, ctx, pool, "colleague@tools.example")
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, colleague.User.ID); err != nil {
			t.Fatal(err)
		}
		colleague.Workspace, colleague.Role = owner.Workspace, domain.RoleMember
		// colleague's own workspace from newAccount is irrelevant: the session names ws.
		h := handlers.NewAssistantHandler(&assistant.Router{
			Model:   fixedInterpreter{`{"intent":"record_sale","question":"","sale":{"lines":[{"product":"green tea","quantity":1}],"customer":"","payment":"cash"},"invoice":{"supplier":"","lines":[]},"period":""}`},
			Catalog: products,
		})
		h.Drafts, h.Exec = drafts, exec
		send := func(acct domain.Account) map[string]any {
			req := httptest.NewRequest("POST", "/assistant/command", strings.NewReader(`{"text":"sell 1 green tea for cash"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "shared-key-0001")
			req = req.WithContext(handlers.WithAccount(req.Context(), acct))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var out map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			return out
		}
		if r := send(owner); r["kind"] != "sale_draft" {
			t.Fatalf("owner = %v", r)
		}
		r := send(colleague)
		if r["kind"] != "error" || r["retry"] == true || r["draft"] != nil || r["execution"] != nil {
			t.Fatalf("collision = %v", r)
		}
	})

	t.Run("cancel says it cannot recall started work", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `INSERT INTO aum_executions (workspace_id, requested_by, tool, idempotency_key, input_hash, input, status, attempts, lease_until)
			VALUES ($1, $2, 'record_sale', 'running-key-01', 'h', '{}', 'running', 1, NOW() + interval '1 minute')`, ws, owner.User.ID); err != nil {
			t.Fatalf("seed: %v", err)
		}
		code, res := call(owner, "POST", "/assistant/executions/running-key-01/cancel", "", "")
		note, _ := res["note"].(string)
		if code != 200 || res["status"] != "cancelled" || !strings.Contains(note, "may still have been saved") {
			t.Fatalf("cancel = %d %v", code, res)
		}
	})

	t.Run("a command's sale draft leaves a durable record", func(t *testing.T) {
		before := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'record_sale'`, ws)
		h := handlers.NewAssistantHandler(&assistant.Router{
			Model:   fixedInterpreter{`{"intent":"record_sale","question":"","sale":{"lines":[{"product":"green tea","quantity":1}],"customer":"","payment":"cash"},"invoice":{"supplier":"","lines":[]},"period":""}`},
			Catalog: products,
		})
		h.Drafts, h.Exec = drafts, exec
		post := func(key string) map[string]any {
			req := httptest.NewRequest("POST", "/assistant/command", strings.NewReader(`{"text":"sell 1 green tea for cash"}`))
			req.Header.Set("Content-Type", "application/json")
			if key != "" {
				req.Header.Set("Idempotency-Key", key)
			}
			req = req.WithContext(handlers.WithAccount(req.Context(), owner))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
				t.Fatalf("command = %d %s", rec.Code, rec.Body)
			}
			return out
		}
		first := post("cmd-key-00001")
		if first["kind"] != "sale_draft" || first["draft"] == nil || first["execution"] == nil {
			t.Fatalf("reply = %v", first)
		}
		// The same command retried (a dropped connection) gives the same draft.
		second := post("cmd-key-00001")
		if first["draft"].(map[string]any)["id"] != second["draft"].(map[string]any)["id"] {
			t.Fatalf("a retry made a second draft: %v vs %v", first["draft"], second["draft"])
		}
		if n := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'record_sale'`, ws); n != before+1 {
			t.Fatalf("records = %d, want %d", n, before+1)
		}
		// A replay shows the draft as it is now: cancel it, retry, and the
		// bar must not show it as reviewable.
		id := int(first["draft"].(map[string]any)["id"].(float64))
		pv, err := drafts.Preview(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := drafts.Cancel(ctx, ws, id, pv.Version, owner.User); err != nil {
			t.Fatal(err)
		}
		third := post("cmd-key-00001")
		d := third["draft"].(map[string]any)
		if d["status"] != "cancelled" || third["message"] != "Draft cancelled. Nothing was recorded." {
			t.Fatalf("replay of a cancelled draft = %v", third)
		}
		// Without a key each command is its own request.
		post("")
		if n := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'record_sale'`, ws); n != before+2 {
			t.Fatalf("records = %d, want %d", n, before+2)
		}
	})

	// #911: the plan is checked at dispatch. A business back on Free once
	// its complimentary month has expired is refused with 402, and nothing
	// runs or is recorded; paying again lets the next request run.
	t.Run("a business on Free after its month expired is refused", func(t *testing.T) {
		ows := other.Workspace.ID
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'trialing', plan = 'trial' WHERE workspace_id = $1`, ows); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - interval '2 months', ends_at = NOW() - interval '1 month' WHERE workspace_id = $1`, ows); err != nil {
			t.Fatal(err)
		}
		if allowed, err := plans.AllowsAum(ctx, ows); err != nil || allowed {
			t.Fatalf("expired month: AllowsAum = %v, %v", allowed, err)
		}
		before := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'record_sale'`, ows)
		code, res := call(other, "POST", "/assistant/tools/record_sale", "free-key-00001", `{"lines":[{"product_id":1,"quantity":1}],"payment":"cash"}`)
		if code != http.StatusPaymentRequired || res["retry"] != false {
			t.Fatalf("free = %d %v, want 402", code, res)
		}
		if n := count(`SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'record_sale'`, ows); n != before {
			t.Fatalf("records = %d, want %d: a refused request must leave none", n, before)
		}
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, ows); err != nil {
			t.Fatal(err)
		}
		if code, res := call(other, "POST", "/assistant/tools/record_sale", "free-key-00002", `{"lines":[{"product_id":1,"quantity":1}],"payment":"cash"}`); code == http.StatusPaymentRequired || code == http.StatusForbidden {
			t.Fatalf("paid again = %d %v", code, res)
		}
	})
}
