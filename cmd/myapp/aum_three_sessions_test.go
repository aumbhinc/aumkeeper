package main

// Three Aum sessions in one business run, block and finish independently
// (#952): a draft waiting for approval (standing in for the website draft
// until Aum Create ships its tool), an inventory replenishment review and an
// expense review, through the real tool registry, objective engine, JSON
// routes and session page actions on a real database. Approving or
// cancelling one leaves the others exactly as they were, and coming back
// later, through a new engine as after a restart, shows the same state.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/accounting"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestThreeAumSessionsRunIndependently(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_three_sessions")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@three-sessions.example")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	// Stock: green tea to draft a sale with, honey below its reorder level.
	products := services.NewProductService(repository.NewProductRepository(repos))
	add := func(sku, name string, stock, level int) domain.Product {
		t.Helper()
		p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: name, Unit: "each",
			Price: 4.50, Cost: 1.20, StockQuantity: stock, ReorderLevel: level, Status: domain.ProductStatusActive}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	tea := add("GT", "Green tea", 10, 0)
	honey := add("HJ", "Honey jar", 1, 5)

	// Books: rent in a finished month two months back, so the review has
	// something to compare in any time zone.
	if err := accounting.SeedCatalog(ctx, pool, int64(ws)); err != nil {
		t.Fatal(err)
	}
	account := func(code string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = $2`, ws, code).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -2, 0)
	if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: int64(ws), Date: month.AddDate(0, 0, 9),
		SourceKey: "three-sessions-rent", Description: "rent", Lines: []accounting.Line{
			{AccountID: account("6150"), DebitCents: 120000},
			{AccountID: account("1100"), CreditCents: 120000},
		}}); err != nil {
		t.Fatal(err)
	}

	// The business is on Intelligent, as main reads it before every step.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	plans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	drafts := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos), Orders: orders, Products: products}
	// The same registry main uses, with the books, so expense_review is in.
	registry, err := newAumRegistry(drafts, products, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	renderer := render.NewRenderer(loadTemplates(t), false)
	// app is what one running server holds; a second one over the same
	// database is a person coming back after a restart or on another page.
	type app struct {
		engine *aumtools.Engine
		mux    *http.ServeMux
	}
	newApp := func() app {
		execStore := aumtools.NewPGStore(pool)
		exec := &aumtools.Executor{Tools: registry, Store: execStore, Plans: plans}
		engine := &aumtools.Engine{Runner: exec, Tools: registry, Store: aumtools.NewPGObjectives(pool), Roles: execStore, Plans: plans}
		objectives := &handlers.AumObjectivesHandler{Engine: engine}
		sessions := &handlers.AumSessionsHandler{Renderer: renderer, Sessions: engine}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /assistant/objectives", objectives.ServeSubmit)
		mux.HandleFunc("GET /assistant/objectives", objectives.ServeList)
		mux.HandleFunc("GET /assistant/objectives/{id}", objectives.ServeObjective)
		mux.HandleFunc("GET /assistant/objectives/{id}/{action}", objectives.ServeObjective)
		mux.Handle("GET /aum/sessions", sessions)
		mux.HandleFunc("POST /aum/sessions/{id}/cancel", sessions.ServeAction)
		mux.HandleFunc("POST /aum/sessions/{id}/steps/{ref}/{decision}", sessions.ServeAction)
		return app{engine: engine, mux: mux}
	}
	first := newApp()
	defer first.engine.Wait()

	call := func(a app, method, path, key, body string) (int, string) {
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
		req = req.WithContext(handlers.WithAccount(req.Context(), owner))
		rec := httptest.NewRecorder()
		a.mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	type task struct {
		Ref    string          `json:"ref"`
		Status string          `json:"status"`
		Output json.RawMessage `json:"output"`
	}
	type reply struct {
		Objective struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"objective"`
		Tasks []task `json:"tasks"`
	}
	get := func(a app, id int64) reply {
		t.Helper()
		code, body := call(a, "GET", fmt.Sprintf("/assistant/objectives/%d", id), "", "")
		var r reply
		if code != http.StatusOK || json.Unmarshal([]byte(body), &r) != nil {
			t.Fatalf("GET objective %d: %d %s", id, code, body)
		}
		return r
	}
	steps := func(r reply) map[string]string {
		m := map[string]string{}
		for _, tk := range r.Tasks {
			m[tk.Ref] = tk.Status
		}
		return m
	}
	waitFor := func(id int64, objective, ref, want string) reply {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			r := get(first, id)
			if r.Objective.Status == objective && (ref == "" || steps(r)[ref] == want) {
				return r
			}
			if time.Now().After(deadline) {
				t.Fatalf("session %d after 15s: %s %v; wanted %s / %s=%s", id, r.Objective.Status, steps(r), objective, ref, want)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	// same fails when a session moved at all: its status, any step's status
	// or any step's result.
	same := func(name string, before, after reply) {
		t.Helper()
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		if string(b) != string(a) {
			t.Errorf("%s changed:\nbefore %s\nafter  %s", name, b, a)
		}
	}
	submit := func(key, plan string) int64 {
		t.Helper()
		code, body := call(first, "POST", "/assistant/objectives", key, plan)
		var r reply
		if code != http.StatusAccepted || json.Unmarshal([]byte(body), &r) != nil {
			t.Fatalf("submit %s: %d %s", key, code, body)
		}
		return r.Objective.ID
	}
	executions := func(id int64, ref string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key = $2`,
			ws, fmt.Sprintf("aumobj-%d-%s", id, ref)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Three sessions started side by side.
	website := submit("three-sessions-website", `{"title":"Website draft for approval","steps":[
		{"ref":"draft","tool":"record_sale","input":{"lines":[{"product_id":`+itoa(tea.ID)+`,"quantity":1}],"payment":"cash"}},
		{"ref":"approve","approval":true,"after":["draft"]},
		{"ref":"check","tool":"sale_draft_status","after":["approve","draft"],"input":{"draft_id":{"from":"draft","path":"draft.id"}}}]}`)
	inventory := submit("three-sessions-inventory", `{"title":"Review inventory replenishment","steps":[
		{"ref":"list","tool":"reorder_list","input":{}},
		{"ref":"ok","approval":true,"after":["list"]},
		{"ref":"recheck","tool":"reorder_list","after":["ok"],"input":{}}]}`)
	expenses := submit("three-sessions-expenses", `{"title":"Analyze my expenses","steps":[
		{"ref":"review","tool":"expense_review","input":{"month":"`+month.Format("2006-01")+`","compare_months":1}}]}`)

	// Two block on a person; the third finishes on its own.
	w := waitFor(website, "running", "approve", "awaiting_approval")
	inv := waitFor(inventory, "running", "ok", "awaiting_approval")
	exp := waitFor(expenses, "succeeded", "review", "succeeded")
	if s := steps(w); s["draft"] != "succeeded" || s["check"] != "pending" {
		t.Errorf("website steps %v", s)
	}
	if s := steps(inv); s["list"] != "succeeded" || s["recheck"] != "pending" {
		t.Errorf("inventory steps %v", s)
	}
	var restock struct {
		Products []struct {
			ProductID int `json:"product_id"`
		} `json:"products"`
	}
	if json.Unmarshal(inv.Tasks[0].Output, &restock) != nil || len(restock.Products) != 1 || restock.Products[0].ProductID != honey.ID {
		t.Errorf("reorder list output %s, want only the honey", inv.Tasks[0].Output)
	}
	var review aumtools.ExpenseReviewOutput
	if json.Unmarshal(exp.Tasks[0].Output, &review) != nil || review.TotalCents != 120000 || review.Month != month.Format("2006-01") {
		t.Errorf("expense review output %s", exp.Tasks[0].Output)
	}

	// Cancelling the website session from the sessions page touches only it.
	if code, _ := call(first, "POST", fmt.Sprintf("/aum/sessions/%d/cancel", website), "", ""); code != http.StatusSeeOther {
		t.Fatalf("cancel website session: %d", code)
	}
	w = waitFor(website, "cancelled", "", "")
	if s := steps(w); s["draft"] != "succeeded" || s["approve"] == "succeeded" || s["check"] == "succeeded" {
		t.Errorf("cancelled website steps %v", s)
	}
	same("inventory session after the website cancel", inv, get(first, inventory))
	same("expense session after the website cancel", exp, get(first, expenses))

	// Approving the inventory session finishes it and touches nothing else.
	if code, _ := call(first, "POST", fmt.Sprintf("/aum/sessions/%d/steps/ok/approve", inventory), "", ""); code != http.StatusSeeOther {
		t.Fatalf("approve inventory session: %d", code)
	}
	inv = waitFor(inventory, "succeeded", "recheck", "succeeded")
	first.engine.Wait()
	same("website session after the inventory approval", w, get(first, website))
	same("expense session after the inventory approval", exp, get(first, expenses))
	// The cancelled session's step after its approval never ran.
	if n := executions(website, "check"); n != 0 {
		t.Errorf("the cancelled session's check ran %d times", n)
	}
	// Approving the cancelled session now is refused and changes nothing.
	if code, _ := call(first, "POST", fmt.Sprintf("/aum/sessions/%d/steps/approve/approve", website), "", ""); code != http.StatusConflict {
		t.Errorf("approving the cancelled session: %d", code)
	}
	same("website session after a late approval", w, get(first, website))

	// Each trail tells only its own story.
	trail := func(id int64) string {
		t.Helper()
		code, body := call(first, "GET", fmt.Sprintf("/assistant/objectives/%d/trail", id), "", "")
		var res struct {
			Events []struct {
				Event string `json:"event"`
			} `json:"events"`
		}
		if code != http.StatusOK || json.Unmarshal([]byte(body), &res) != nil {
			t.Fatalf("trail %d: %d %s", id, code, body)
		}
		var kinds []string
		for _, e := range res.Events {
			kinds = append(kinds, e.Event)
		}
		return "," + strings.Join(kinds, ",") + ","
	}
	if tr := trail(website); !strings.Contains(tr, ",objective_cancelled,") && !strings.Contains(tr, ",cancelled,") || strings.Contains(tr, ",approved,") {
		t.Errorf("website trail %s", tr)
	}
	if tr := trail(inventory); !strings.Contains(tr, ",approved,") || strings.Contains(tr, "cancelled") {
		t.Errorf("inventory trail %s", tr)
	}
	if tr := trail(expenses); strings.Contains(tr, "approved") || strings.Contains(tr, "cancelled") || strings.Contains(tr, "awaiting_approval") {
		t.Errorf("expense trail %s", tr)
	}

	// Leaving and coming back: a new engine over the same database shows
	// every session exactly as it was, in the JSON and on the page.
	later := newApp()
	same("website session after coming back", w, get(later, website))
	same("inventory session after coming back", inv, get(later, inventory))
	same("expense session after coming back", exp, get(later, expenses))
	code, body := call(later, "GET", "/assistant/objectives", "", "")
	var listed struct {
		Sessions []struct {
			ID      int64  `json:"id"`
			Status  string `json:"status"`
			Blocked bool   `json:"blocked"`
		} `json:"sessions"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil || len(listed.Sessions) != 3 {
		t.Fatalf("session list: %d %s", code, body)
	}
	want := map[int64]string{website: "cancelled", inventory: "succeeded", expenses: "succeeded"}
	for _, s := range listed.Sessions {
		if want[s.ID] != s.Status || s.Blocked {
			t.Errorf("listed session %d: %s blocked=%v, want %s", s.ID, s.Status, s.Blocked, want[s.ID])
		}
	}
	code, page := call(later, "GET", "/aum/sessions", "", "")
	if code != http.StatusOK {
		t.Fatalf("sessions page: %d", code)
	}
	for _, title := range []string{"Website draft for approval", "Review inventory replenishment", "Analyze my expenses"} {
		if !strings.Contains(page, title) {
			t.Errorf("sessions page lacks %q", title)
		}
	}

	// Nothing was sold or taken from stock: drafts wait for a person.
	var orderCount, teaStock int
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM orders WHERE workspace_id = $1),
		(SELECT stock_quantity FROM products WHERE id = $2)`, ws, tea.ID).Scan(&orderCount, &teaStock); err != nil {
		t.Fatal(err)
	}
	if orderCount != 0 || teaStock != 10 {
		t.Errorf("orders = %d, tea stock = %d; want 0 and 10", orderCount, teaStock)
	}
}
