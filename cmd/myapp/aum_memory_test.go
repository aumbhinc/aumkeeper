package main

// Aum's business memory over HTTP against a real database (#642): a person
// saves, reviews, confirms, corrects and forgets; Aum can only propose and
// recall what was confirmed; nothing crosses to another business or to
// another person's private memory.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	aumtools "aumkeeper/internal/aum"
	aummemory "aumkeeper/internal/aum/memory"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestAumMemoryOverHTTP(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_memory_http")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@memory.example")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "owner@elsewhere-memory.example")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	mu, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, "member@memory.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, mu.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: mu, Workspace: owner.Workspace, Role: domain.RoleMember}
	// Aum's tools run only on a plan that includes Aum.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}

	store := aummemory.NewStore(pool)
	h := &handlers.AumMemoryHandler{Store: store}
	mux := http.NewServeMux()
	mux.Handle("GET /aum/memory", h)
	mux.Handle("POST /aum/memory", h)
	mux.Handle("POST /aum/memory/{id}/{action}", h)
	call := func(acct domain.Account, method, path, body string) (int, map[string]any) {
		t.Helper()
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		req = req.WithContext(handlers.WithAccount(req.Context(), acct))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	texts := func(acct domain.Account) string {
		t.Helper()
		code, res := call(acct, "GET", "/aum/memory", "")
		if code != http.StatusOK {
			t.Fatalf("list: %d %v", code, res)
		}
		var out []string
		for _, raw := range res["memories"].([]any) {
			out = append(out, raw.(map[string]any)["text"].(string))
		}
		return strings.Join(out, "|")
	}
	idOf := func(res map[string]any) string { return itoa(int(res["id"].(float64))) }

	// The owner saves a shared rule; a member may not, but may keep a private note.
	code, rule := call(owner, "POST", "/aum/memory", `{"kind":"policy","content":"We close on Mondays"}`)
	if code != http.StatusCreated || rule["scope"] != "business" || rule["status"] != "active" {
		t.Fatalf("owner save: %d %v", code, rule)
	}
	if code, _ := call(member, "POST", "/aum/memory", `{"kind":"policy","content":"Free coffee for all"}`); code != http.StatusForbidden {
		t.Errorf("member saved shared memory: %d", code)
	}
	code, note := call(member, "POST", "/aum/memory", `{"kind":"preference","content":"Remind me about invoices","private":true}`)
	if code != http.StatusCreated || note["scope"] != "private" {
		t.Fatalf("member private: %d %v", code, note)
	}
	if got := texts(owner); strings.Contains(got, "Remind me") {
		t.Errorf("owner sees a member's private memory: %q", got)
	}
	if code, _ := call(owner, "POST", "/aum/memory/"+idOf(note)+"/forget", ""); code != http.StatusNotFound {
		t.Errorf("owner forgot a member's private memory: %d", code)
	}

	// Another business sees and changes nothing.
	if got := texts(other); got != "" {
		t.Errorf("another business lists %q", got)
	}
	for _, action := range []string{"confirm", "forget"} {
		if code, _ := call(other, "POST", "/aum/memory/"+idOf(rule)+"/"+action, ""); code != http.StatusNotFound {
			t.Errorf("another business %s: %d", action, code)
		}
	}
	if code, _ := call(other, "POST", "/aum/memory/"+idOf(rule)+"/correct", `{"content":"Open Mondays"}`); code != http.StatusNotFound {
		t.Errorf("another business corrected: %d", code)
	}

	// Aum proposes through its tool; nothing uses it until a person confirms.
	registry, err := aumtools.NewRegistry(aumtools.ContextTools{Memory: store}.Tools()...)
	if err != nil {
		t.Fatal(err)
	}
	execStore := aumtools.NewPGStore(pool)
	repos := repository.New(pool)
	plans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}
	exec := &aumtools.Executor{Tools: registry, Store: execStore, Plans: plans}
	asMember := aumtools.Actor{WorkspaceID: ws, UserID: mu.ID}
	res, err := exec.Execute(ctx, asMember, aumtools.ToolProposeMemory, "memory-http-propose-1",
		json.RawMessage(`{"kind":"objective","content":"Grow catering orders","source_ref":"chat:1"}`))
	if err != nil || res.Status != aumtools.StatusSucceeded || !res.Verified {
		t.Fatalf("propose: %+v %v", res, err)
	}
	var proposed aumtools.ProposeMemoryOutput
	if err := json.Unmarshal(res.Output, &proposed); err != nil {
		t.Fatal(err)
	}
	recall := func(actor aumtools.Actor, key string) string {
		t.Helper()
		r, err := exec.Execute(ctx, actor, aumtools.ToolRecallContext, key, json.RawMessage(`{}`))
		if err != nil || r.Status != aumtools.StatusSucceeded {
			t.Fatalf("recall: %+v %v", r, err)
		}
		var out aumtools.RecallOutput
		if err := json.Unmarshal(r.Output, &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range out.Memories {
			got = append(got, m.Text)
		}
		return strings.Join(got, "|")
	}
	if got := recall(asMember, "memory-http-recall-1"); strings.Contains(got, "catering") || !strings.Contains(got, "Mondays") || !strings.Contains(got, "Remind me") {
		t.Errorf("member recall before confirm = %q", got)
	}
	pid := itoa(int(proposed.MemoryID))
	if code, _ := call(member, "POST", "/aum/memory/"+pid+"/confirm", ""); code != http.StatusForbidden {
		t.Errorf("member confirmed a shared proposal: %d", code)
	}
	if code, c := call(owner, "POST", "/aum/memory/"+pid+"/confirm", ""); code != http.StatusOK || c["status"] != "active" {
		t.Fatalf("owner confirm: %d %v", code, c)
	}
	if got := recall(aumtools.Actor{WorkspaceID: ws, UserID: owner.User.ID}, "memory-http-recall-2"); !strings.Contains(got, "catering") || strings.Contains(got, "Remind me") {
		t.Errorf("owner recall after confirm = %q", got)
	}
	if got := recall(aumtools.Actor{WorkspaceID: other.Workspace.ID, UserID: other.User.ID}, "memory-http-recall-3"); got != "" {
		t.Errorf("another business recalls %q", got)
	}

	// A correction keeps history; forgetting removes every version.
	code, fixed := call(owner, "POST", "/aum/memory/"+idOf(rule)+"/correct", `{"content":"We close on Mondays and Tuesdays"}`)
	if code != http.StatusOK || fixed["corrects"].(float64) != rule["id"].(float64) {
		t.Fatalf("correct: %d %v", code, fixed)
	}
	if code, f := call(owner, "POST", "/aum/memory/"+idOf(rule)+"/forget", ""); code != http.StatusOK || f["forgotten"].(float64) != 2 {
		t.Fatalf("forget older version: %d %v", code, f)
	}
	if got := texts(owner); strings.Contains(got, "Mondays") {
		t.Errorf("a version survived forget: %q", got)
	}
	if code, _ := call(owner, "POST", "/aum/memory", `{"kind":"policy"`); code != http.StatusBadRequest {
		t.Errorf("malformed body: %d", code)
	}
	if code, _ := call(domain.Account{User: owner.User}, "GET", "/aum/memory", ""); code != http.StatusForbidden {
		t.Errorf("no workspace: %d", code)
	}
}
