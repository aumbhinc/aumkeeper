package main

// One Idempotency-Key, one model call (#1577): the command bar and the Aum
// session form, on a real database, with scripted models.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// heldCall counts model calls and can hold one until released, or fail the
// next one.
type heldCall struct {
	calls   atomic.Int32
	fail    atomic.Bool
	hold    chan struct{} // nil: answer at once
	entered chan struct{}
}

func (h *heldCall) call(ctx context.Context) error {
	h.calls.Add(1)
	if h.entered != nil {
		h.entered <- struct{}{}
	}
	if h.hold != nil {
		select {
		case <-h.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if h.fail.Swap(false) {
		return errors.New("provider down")
	}
	return nil
}

func (h *heldCall) block() {
	h.hold, h.entered = make(chan struct{}), make(chan struct{}, 8)
}

func (h *heldCall) open() { h.hold, h.entered = nil, nil }

type heldInterpreter struct{ heldCall }

func (m *heldInterpreter) Interpret(ctx context.Context, in assistant.Input) (json.RawMessage, error) {
	if err := m.call(ctx); err != nil {
		return nil, err
	}
	sale := `{"lines":[],"customer":"","payment":""}`
	intent, question := "clarify", "Which tea?"
	if strings.HasPrefix(in.Command, "sell") {
		intent, question = "record_sale", ""
		sale = `{"lines":[{"product":"green tea","quantity":1}],"customer":"","payment":"cash"}`
	}
	return json.RawMessage(`{"intent":"` + intent + `","question":"` + question + `","sale":` + sale +
		`,"invoice":{"supplier":"","lines":[]},"period":""}`), nil
}

type heldPlanner struct{ heldCall }

func (m *heldPlanner) DraftPlan(ctx context.Context, _ aumtools.PlanRequest) (json.RawMessage, error) {
	if err := m.call(ctx); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"title":"Stock check","unsupported":"","steps":[
		{"ref":"low","tool":"reorder_list","input_json":"{}","after":[],"approval":false}]}`), nil
}

type sameKeyRig struct {
	pool      *pgxpool.Pool
	owner     domain.Account
	other     domain.Account // another business
	colleague domain.Account // the owner's business, another person
	exec      *aumtools.Executor
	products  *services.ProductService
	drafts    *services.SaleDrafts
}

func newSameKeyRig(t *testing.T, schema string) *sameKeyRig {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	r := &sameKeyRig{pool: pool}
	r.owner = newAccount(t, ctx, pool, "owner@once.example")
	r.other = newAccount(t, ctx, pool, "owner@other-once.example")
	r.colleague = newAccount(t, ctx, pool, "colleague@once.example")
	r.owner.Role, r.other.Role = domain.RoleOwner, domain.RoleOwner
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`,
		r.owner.Workspace.ID, r.colleague.User.ID); err != nil {
		t.Fatal(err)
	}
	r.colleague.Workspace, r.colleague.Role = r.owner.Workspace, domain.RoleMember
	r.products = services.NewProductService(repository.NewProductRepository(repos))
	for _, a := range []domain.Account{r.owner, r.other} {
		if _, err := r.products.CreateProductAs(ctx, domain.Product{WorkspaceID: a.Workspace.ID, SKU: "GT", Name: "Green tea",
			Unit: "each", Price: 4.50, Cost: 1.20, StockQuantity: 10, Status: domain.ProductStatusActive}, a.User); err != nil {
			t.Fatal(err)
		}
	}
	r.drafts = &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos),
		Orders: services.NewOrderService(repository.NewOrderRepository(repos), time.UTC), Products: r.products}
	registry, err := newAumRegistry(r.drafts, r.products, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent'`); err != nil {
		t.Fatal(err)
	}
	r.exec = &aumtools.Executor{Tools: registry, Store: aumtools.NewPGStore(pool),
		Plans: services.AumPlans{Subs: repository.NewSubscriptionRepository(repos),
			Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}}
	return r
}

func TestCommandWithOneKeyAsksTheModelOnce(t *testing.T) {
	r := newSameKeyRig(t, "same_key_command")
	ctx := context.Background()
	model := &heldInterpreter{}
	h := handlers.NewAssistantHandler(&assistant.Router{Model: model, Catalog: r.products})
	h.Drafts, h.Exec = r.drafts, r.exec

	send := func(reqCtx context.Context, acct domain.Account, key, text string) map[string]any {
		body, _ := json.Marshal(map[string]string{"text": text})
		req := httptest.NewRequest("POST", "/assistant/command", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req = req.WithContext(handlers.WithAccount(reqCtx, acct))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Errorf("reply %d %s", rec.Code, rec.Body)
		}
		return out
	}
	calls := func(want int32, when string) {
		t.Helper()
		if got := model.calls.Load(); got != want {
			t.Fatalf("%s: %d model calls, want %d", when, got, want)
		}
	}
	draftID := func(reply map[string]any) any {
		t.Helper()
		d, ok := reply["draft"].(map[string]any)
		if !ok {
			t.Fatalf("no draft in %v", reply)
		}
		return d["id"]
	}

	t.Run("sent again gives the same answer", func(t *testing.T) {
		first := send(ctx, r.owner, "key-sale-0001", "sell a green tea")
		again := send(ctx, r.owner, "key-sale-0001", "sell a green tea")
		calls(1, "sale sent twice")
		if draftID(first) != draftID(again) {
			t.Fatalf("drafts %v and %v", draftID(first), draftID(again))
		}
		// An answer no tool stores is kept too.
		q := send(ctx, r.owner, "key-ask-00001", "tea")
		q2 := send(ctx, r.owner, "key-ask-00001", "tea")
		calls(2, "question sent twice")
		if q["kind"] != "clarify" || q2["kind"] != "clarify" || q2["message"] != q["message"] {
			t.Fatalf("%v then %v", q, q2)
		}
	})

	t.Run("a new key asks again", func(t *testing.T) {
		send(ctx, r.owner, "key-ask-00002", "tea")
		calls(3, "same words, new key")
	})

	t.Run("the key is not another command's", func(t *testing.T) {
		out := send(ctx, r.owner, "key-ask-00002", "coffee")
		calls(3, "other words, used key")
		if out["kind"] != "error" || out["retry"] == true {
			t.Fatalf("reply = %v", out)
		}
	})

	t.Run("another person or business asks for itself", func(t *testing.T) {
		mine := send(ctx, r.owner, "key-shared-01", "tea")
		calls(4, "first use")
		if got := send(ctx, r.colleague, "key-shared-01", "tea"); got["kind"] != mine["kind"] {
			t.Fatalf("colleague = %v", got)
		}
		calls(5, "another person")
		send(ctx, r.other, "key-shared-01", "tea")
		calls(6, "another business")
		theirs := send(ctx, r.other, "key-sale-0001", "sell a green tea")
		calls(7, "another business, the owner's sale key")
		if draftID(theirs) == draftID(send(ctx, r.owner, "key-sale-0001", "sell a green tea")) {
			t.Fatal("another business got the owner's draft")
		}
		calls(7, "the owner again")
	})

	t.Run("a failed try can be repeated", func(t *testing.T) {
		model.fail.Store(true)
		if out := send(ctx, r.owner, "key-fail-0001", "tea"); out["kind"] != "error" || out["retry"] != true {
			t.Fatalf("failure = %v", out)
		}
		if out := send(ctx, r.owner, "key-fail-0001", "tea"); out["kind"] != "clarify" {
			t.Fatalf("retry = %v", out)
		}
		calls(9, "failure then retry")
	})

	t.Run("two at once ask once", func(t *testing.T) {
		model.block()
		defer model.open()
		done := make(chan map[string]any)
		go func() { done <- send(ctx, r.owner, "key-twice-001", "sell a green tea") }()
		<-model.entered
		second := make(chan map[string]any)
		go func() { second <- send(ctx, r.owner, "key-twice-001", "sell a green tea") }()
		select {
		case out := <-second:
			if out["kind"] != "error" || out["retry"] != true || out["retry_after"] == nil {
				t.Errorf("second = %v", out)
			}
		case <-time.After(5 * time.Second):
			t.Error("the second request did not come back while the first was working")
			defer func() { <-second }()
		}
		close(model.hold)
		first := <-done
		calls(10, "two at once")
		if draftID(send(ctx, r.owner, "key-twice-001", "sell a green tea")) != draftID(first) {
			t.Fatal("the retry got another draft")
		}
		calls(10, "retry after two at once")
	})

	t.Run("an answer paid for is kept when the client gives up", func(t *testing.T) {
		model.block()
		reqCtx, giveUp := context.WithCancel(ctx)
		done := make(chan map[string]any)
		go func() { done <- send(reqCtx, r.owner, "key-gone-0001", "tea") }()
		<-model.entered
		giveUp()
		time.Sleep(50 * time.Millisecond)
		close(model.hold)
		<-done
		model.open()
		if out := send(ctx, r.owner, "key-gone-0001", "tea"); out["kind"] != "clarify" {
			t.Fatalf("retry = %v", out)
		}
		calls(11, "client gave up, then retried")
	})

	t.Run("a run cut off by a crash is taken over after its lease", func(t *testing.T) {
		send(ctx, r.owner, "key-crash-001", "tea")
		calls(12, "first try")
		// As a machine that died mid-call leaves it.
		set := func(lease string) {
			tag, err := r.pool.Exec(ctx, `UPDATE aum_executions SET status = 'running', output = NULL,
				lease_until = NOW() + $1::interval WHERE id = (SELECT MAX(id) FROM aum_executions)`, lease)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatal(err)
			}
		}
		set("1 minute")
		if out := send(ctx, r.owner, "key-crash-001", "tea"); out["retry"] != true {
			t.Fatalf("while leased = %v", out)
		}
		calls(12, "while leased")
		set("-1 second")
		if out := send(ctx, r.owner, "key-crash-001", "tea"); out["kind"] != "clarify" {
			t.Fatalf("after the lease = %v", out)
		}
		calls(13, "after the lease")
	})
}

func TestSessionFormAsksThePlannerOnce(t *testing.T) {
	r := newSameKeyRig(t, "same_key_session")
	ctx := context.Background()
	model := &heldPlanner{}
	roles := aumtools.NewPGStore(r.pool)
	engine := &aumtools.Engine{Runner: r.exec, Tools: r.exec.Tools, Store: aumtools.NewPGObjectives(r.pool),
		Roles: roles, Plans: r.exec.Plans, Claims: r.exec}
	defer engine.Wait()
	planner := &aumtools.Planner{Model: model, Tools: r.exec.Tools, Catalog: aumtools.DefaultPlannerCatalog()}
	h := &handlers.AumSessionsHandler{Start: func(ctx context.Context, a aumtools.Actor, key, job string) (aumtools.Objective, error) {
		obj, _, _, err := engine.StartFromWords(ctx, a, key, job, planner)
		return obj, err
	}}
	send := func(key string) string {
		form := url.Values{"key": {key}, "job": {"Review my stock"}}
		req := httptest.NewRequest("POST", "/aum/sessions", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(handlers.WithAccount(ctx, r.owner))
		rec := httptest.NewRecorder()
		h.ServeStart(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("start = %d", rec.Code)
		}
		return rec.Header().Get("Location")
	}
	sessions := func() (n int) {
		if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM aum_objectives`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	model.block()
	done := make(chan string)
	go func() { done <- send("session-twice-0001") }()
	<-model.entered
	second := make(chan string)
	go func() { second <- send("session-twice-0001") }()
	select {
	case to := <-second:
		if to != "/aum/sessions?done=planning" {
			t.Errorf("second went to %q", to)
		}
	case <-time.After(5 * time.Second):
		t.Error("the second request asked the planner too")
		defer func() { <-second }()
	}
	close(model.hold)
	if to := <-done; !strings.HasSuffix(to, "done=started") {
		t.Errorf("first went to %q", to)
	}
	model.open()
	if to := send("session-twice-0001"); to != "/aum/sessions?done=again" {
		t.Errorf("sent after it started: %q", to)
	}
	if n, s := model.calls.Load(), sessions(); n != 1 || s != 1 {
		t.Fatalf("%d model calls, %d sessions", n, s)
	}

	// A try that failed asks again.
	model.fail.Store(true)
	form := url.Values{"key": {"session-fail-00001"}, "job": {"Review my stock"}}
	if _, _, _, err := engine.StartFromWords(ctx, aumtools.Actor{WorkspaceID: r.owner.Workspace.ID, UserID: r.owner.User.ID},
		form.Get("key"), form.Get("job"), planner); err == nil {
		t.Fatal("the failure was not reported")
	}
	if to := send("session-fail-00001"); !strings.HasSuffix(to, "done=started") {
		t.Errorf("retry went to %q", to)
	}
	if n, s := model.calls.Load(), sessions(); n != 3 || s != 2 {
		t.Fatalf("after a retry: %d model calls, %d sessions", n, s)
	}
}
