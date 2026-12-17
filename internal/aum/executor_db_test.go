package aum

// The executor and the sale tools against a real database: idempotency,
// tenant isolation, roles, restart recovery, cancellation and
// verification (#641). Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// aumPool gives the test its own schema with every migration applied.
func aumPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if c, err := pgxpool.New(context.Background(), dbURL); err == nil {
			c.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			c.Close()
		}
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// shop is one business: its owner, a member, a product and an actor for
// each person.
type shop struct {
	ws            int
	owner, member domain.User
	tea           domain.Product
}

func (s shop) asOwner() Actor {
	return Actor{WorkspaceID: s.ws, UserID: s.owner.ID, Role: domain.RoleOwner}
}
func (s shop) asMember() Actor {
	return Actor{WorkspaceID: s.ws, UserID: s.member.ID, Role: domain.RoleMember}
}

type fixture struct {
	pool   *pgxpool.Pool
	store  *PGStore
	drafts *services.SaleDrafts
	a, b   shop
}

func newFixture(t *testing.T, schema string) *fixture {
	t.Helper()
	ctx := context.Background()
	pool := aumPool(t, schema)
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	products := services.NewProductService(repository.NewProductRepository(repos))
	f := &fixture{pool: pool, store: NewPGStore(pool)}
	f.drafts = &services.SaleDrafts{
		Drafts:   repository.NewAssistantDrafts(repos),
		Orders:   services.NewOrderService(repository.NewOrderRepository(repos), time.UTC),
		Products: products,
	}
	mk := func(name string) shop {
		owner, err := accounts.UpsertUser(ctx, "owner@"+name+".example")
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		member, err := accounts.UpsertUser(ctx, "member@"+name+".example")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws.ID, member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
			t.Fatal(err)
		}
		tea, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "GT", Name: "Green tea", Unit: "each",
			Price: 4.50, Cost: 1.20, StockQuantity: 10, Status: domain.ProductStatusActive}, owner)
		if err != nil {
			t.Fatal(err)
		}
		return shop{ws: ws.ID, owner: owner, member: member, tea: tea}
	}
	f.a, f.b = mk("shop-a"), mk("shop-b")
	return f
}

func (f *fixture) executor(t *testing.T, extra ...Tool) *Executor {
	t.Helper()
	r, err := NewRegistry(append(SaleTools(f.drafts), extra...)...)
	if err != nil {
		t.Fatal(err)
	}
	// Every business here has Aum; plan checks are tested with their own
	// PlanCheck (dispatch_policy_db_test.go).
	return &Executor{Tools: r, Store: f.store, Plans: allPlans{}}
}

func (f *fixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) events(t *testing.T, ws int, id int64) string {
	t.Helper()
	ev, err := f.store.Events(context.Background(), ws, id)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(ev, ",")
}

func saleInput(productID, qty int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"lines":[{"product_id":%d,"quantity":%d}],"payment":"cash","customer":""}`, productID, qty))
}

func draftOf(t *testing.T, r Result) services.SalePreview {
	t.Helper()
	var out SaleDraftOutput
	if err := json.Unmarshal(r.Output, &out); err != nil {
		t.Fatalf("output %s: %v", r.Output, err)
	}
	return out.Draft
}

// record_sale prepares a draft through the canonical service, verifies it,
// and records nothing: no order, no stock change.
func TestRecordSaleDraftsOnly(t *testing.T) {
	f := newFixture(t, "aum_record_sale")
	ctx := context.Background()
	ex := f.executor(t)

	res, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "sale-key-0001", saleInput(f.a.tea.ID, 2))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusSucceeded || !res.Verified || res.Replayed || res.Attempts != 1 {
		t.Fatalf("result = %+v", res)
	}
	var out SaleDraftOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if !out.NeedsApproval || out.Draft.Status != "pending" || len(out.Draft.Lines) != 1 || out.Draft.Lines[0].Quantity != 2 ||
		out.Draft.Lines[0].ProductID != f.a.tea.ID || out.Draft.Total != 900 {
		t.Fatalf("draft = %+v", out)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws); n != 0 {
		t.Errorf("%d orders placed by a draft tool", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, f.a.tea.ID); n != 10 {
		t.Errorf("stock = %d, want 10", n)
	}
	if got := f.events(t, f.a.ws, res.ExecutionID); got != "started,succeeded" {
		t.Errorf("events = %s", got)
	}

	// The read tool reports the same draft, in the same workspace.
	st, err := ex.Execute(ctx, f.a.asOwner(), ToolSaleDraftStatus, "status-key-01", json.RawMessage(fmt.Sprintf(`{"draft_id":%d}`, out.Draft.ID)))
	if err != nil || st.Status != StatusSucceeded || draftOf(t, st).ID != out.Draft.ID {
		t.Fatalf("status = %+v, %v", st, err)
	}

	// Input of the wrong shape (unknown fields, names instead of IDs, a
	// workspace named by the caller) is refused before anything is stored
	// or run (#909).
	for i, in := range []string{
		`{"lines":[{"product":"Green tea","quantity":1}]}`,
		`{"lines":[{"product_id":1,"quantity":1}],"workspace_id":2}`,
		`{"lines":[{"product_id":"1","quantity":1}]}`,
		`{"payment":"cash"}`,
	} {
		key := fmt.Sprintf("bad-shape-%03d", i)
		if r, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, key, json.RawMessage(in)); !errors.Is(err, ErrBadInput) {
			t.Errorf("input %s: %+v, %v", in, r, err)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE idempotency_key LIKE 'bad-shape-%'`); n != 0 {
		t.Errorf("refused inputs left %d records", n)
	}
	// Well-formed input the tool refuses (an empty sale, a zero quantity,
	// an unknown payment) is a stored, non-retryable failure.
	for i, in := range []string{
		`{"lines":[],"payment":"cash"}`,
		fmt.Sprintf(`{"lines":[{"product_id":%d,"quantity":0}]}`, f.a.tea.ID),
		fmt.Sprintf(`{"lines":[{"product_id":%d,"quantity":1}],"payment":"bitcoin"}`, f.a.tea.ID),
	} {
		r, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, fmt.Sprintf("bad-input-%03d", i), json.RawMessage(in))
		if err != nil || r.Status != StatusFailed || r.Error == "" || r.Retryable {
			t.Errorf("input %s: %+v, %v", in, r, err)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, f.a.ws); n != 1 {
		t.Errorf("%d drafts, want 1", n)
	}
}

// A retry with the same key returns the stored result and does not run
// the tool again, even when many arrive at once; a key reused for another
// request is refused.
func TestIdempotency(t *testing.T) {
	f := newFixture(t, "aum_idempotency")
	ctx := context.Background()
	ex := f.executor(t)

	first, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "same-key-0001", saleInput(f.a.tea.ID, 1))
	if err != nil {
		t.Fatal(err)
	}
	// Same request, different spacing: same canonical input.
	again, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "same-key-0001",
		json.RawMessage(fmt.Sprintf(`{ "lines": [ {"product_id": %d, "quantity": 1} ], "payment": "cash", "customer": "" }`, f.a.tea.ID)))
	if err != nil {
		t.Fatal(err)
	}
	if !again.Replayed || again.ExecutionID != first.ExecutionID || draftOf(t, again).ID != draftOf(t, first).ID || again.Attempts != 1 {
		t.Fatalf("replay = %+v, first = %+v", again, first)
	}
	if _, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "same-key-0001", saleInput(f.a.tea.ID, 3)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("different input, same key: %v", err)
	}
	if _, err := ex.Execute(ctx, f.a.asOwner(), ToolSaleDraftStatus, "same-key-0001", json.RawMessage(`{"draft_id":1}`)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("different tool, same key: %v", err)
	}
	if got := f.events(t, f.a.ws, first.ExecutionID); got != "started,succeeded,replayed" {
		t.Errorf("events = %s", got)
	}

	// Ten at once with a fresh key: one draft, one execution.
	var wg sync.WaitGroup
	results := make([]Result, 10)
	errs := make([]error, 10)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "race-key-0001", saleInput(f.a.tea.ID, 4))
		}()
	}
	wg.Wait()
	ran := 0
	for i, r := range results {
		switch {
		case errors.Is(errs[i], ErrInProgress):
		case errs[i] != nil:
			t.Errorf("racer %d: %v", i, errs[i])
		case r.Status != StatusSucceeded:
			t.Errorf("racer %d: %+v", i, r)
		case !r.Replayed:
			ran++
		}
	}
	if ran != 1 {
		t.Errorf("%d racers ran the tool, want 1", ran)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key = 'race-key-0001'`, f.a.ws); n != 1 {
		t.Errorf("%d executions for one key", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, f.a.ws); n != 2 {
		t.Errorf("%d drafts, want 2 (one per key)", n)
	}
}

// Nothing crosses workspaces: keys, records, products and drafts are all
// scoped to the actor's own business, and membership is checked in the
// database, not taken from the caller.
func TestTenantIsolation(t *testing.T) {
	f := newFixture(t, "aum_tenants")
	ctx := context.Background()
	ex := f.executor(t)

	ra, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "shared-key-01", saleInput(f.a.tea.ID, 1))
	if err != nil || ra.Status != StatusSucceeded {
		t.Fatalf("A: %+v, %v", ra, err)
	}
	// The same key in B is B's own request.
	rb, err := ex.Execute(ctx, f.b.asOwner(), ToolRecordSale, "shared-key-01", saleInput(f.b.tea.ID, 2))
	if err != nil || rb.Status != StatusSucceeded || rb.Replayed || rb.ExecutionID == ra.ExecutionID {
		t.Fatalf("B: %+v, %v", rb, err)
	}

	// B cannot sell A's product, see A's draft, or read or cancel A's request.
	cross, err := ex.Execute(ctx, f.b.asOwner(), ToolRecordSale, "cross-prod-01", saleInput(f.a.tea.ID, 1))
	if err != nil || cross.Status != StatusFailed || cross.Retryable {
		t.Errorf("B selling A's product: %+v, %v", cross, err)
	}
	peek, err := ex.Execute(ctx, f.b.asOwner(), ToolSaleDraftStatus, "cross-peek-01", json.RawMessage(fmt.Sprintf(`{"draft_id":%d}`, draftOf(t, ra).ID)))
	if err != nil || peek.Status != StatusFailed || strings.Contains(string(peek.Output), "Green tea") {
		t.Errorf("B reading A's draft: %+v, %v", peek, err)
	}
	if _, err := ex.Status(ctx, f.b.asOwner(), "only-in-a-001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("status of a key B never used: %v", err)
	}
	if _, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "only-in-a-001", saleInput(f.a.tea.ID, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Status(ctx, f.b.asOwner(), "only-in-a-001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("B reading A's request: %v", err)
	}
	if _, err := ex.Cancel(ctx, f.b.asOwner(), "only-in-a-001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("B cancelling A's request: %v", err)
	}

	// B's owner claiming A's workspace is not a member there.
	forged := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, forged, ToolRecordSale, "forged-key-01", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("forged actor: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE idempotency_key = 'forged-key-01'`); n != 0 {
		t.Errorf("a denied request left %d records", n)
	}

	// A removed member is refused at once, whatever their session says.
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "removed-key-1", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("removed member: %v", err)
	}

	// Drafts landed only where they belong.
	for _, s := range []shop{f.a, f.b} {
		rows, err := f.pool.Query(ctx, `SELECT payload FROM assistant_drafts WHERE workspace_id = $1`, s.ws)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var p []byte
			if err := rows.Scan(&p); err != nil {
				t.Fatal(err)
			}
			var d struct {
				Lines []struct {
					ProductID int `json:"product_id"`
				} `json:"lines"`
			}
			if err := json.Unmarshal(p, &d); err != nil {
				t.Fatal(err)
			}
			for _, l := range d.Lines {
				if l.ProductID != s.tea.ID {
					t.Errorf("workspace %d holds draft %s", s.ws, p)
				}
			}
		}
		rows.Close()
	}
}

// The role comes from the database: a member whose session claims owner
// still cannot cancel someone else's request.
func TestRoleFromDatabase(t *testing.T) {
	f := newFixture(t, "aum_roles")
	ctx := context.Background()
	hold := make(chan struct{})
	started := make(chan struct{}, 1)
	slow := Tool{
		Name: "slow_read", Tier: TierRead,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(ctx context.Context, _ Actor, _ json.RawMessage) (json.RawMessage, error) {
			started <- struct{}{}
			select {
			case <-hold:
			case <-ctx.Done():
			}
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	ex := f.executor(t, slow)
	done := make(chan Result, 1)
	go func() {
		r, _ := ex.Execute(ctx, f.a.asOwner(), "slow_read", "owner-run-001", json.RawMessage(`{}`))
		done <- r
	}()
	<-started
	pretend := Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleOwner}
	if _, err := ex.Cancel(ctx, pretend, "owner-run-001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("member posing as owner cancelled: %v", err)
	}
	close(hold)
	if r := <-done; r.Status != StatusSucceeded {
		t.Errorf("run = %+v", r)
	}
}

// After a crash a running record's lease runs out. A rerunnable tool is
// resumed; any other is reported as interrupted and not run again. While
// the lease holds, a retry is told the request is still running.
func TestRestartRecovery(t *testing.T) {
	f := newFixture(t, "aum_restart")
	ctx := context.Background()
	calls := 0
	once := Tool{
		Name: "once_only", Tier: TierRead, Rerunnable: false,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{}`), nil
		},
	}
	ex := f.executor(t, once)
	now := time.Now()

	crash := func(tool, key string, input json.RawMessage, rerunnable bool, lease time.Time) {
		t.Helper()
		canon, err := canonical(input)
		if err != nil {
			t.Fatal(err)
		}
		_, run, err := f.store.Begin(ctx, Start{WorkspaceID: f.a.ws, ActorID: f.a.owner.ID, Tool: tool, Key: key,
			InputHash: inputHash(tool, canon), Input: canon, Rerunnable: rerunnable, Now: now.Add(-time.Hour), LeaseUntil: lease})
		if err != nil || !run {
			t.Fatalf("begin %s: run=%v err=%v", key, run, err)
		}
		// ... and the process dies before Finish.
	}

	crash(ToolRecordSale, "crashed-sale1", saleInput(f.a.tea.ID, 1), true, now.Add(-time.Minute))
	r, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "crashed-sale1", saleInput(f.a.tea.ID, 1))
	if err != nil || r.Status != StatusSucceeded || r.Attempts != 2 || !r.Verified || r.Replayed {
		t.Fatalf("resumed sale: %+v, %v", r, err)
	}
	if got := f.events(t, f.a.ws, r.ExecutionID); got != "started,resumed,succeeded" {
		t.Errorf("events = %s", got)
	}

	crash("once_only", "crashed-once1", json.RawMessage(`{}`), false, now.Add(-time.Minute))
	r, err = ex.Execute(ctx, f.a.asOwner(), "once_only", "crashed-once1", json.RawMessage(`{}`))
	if err != nil || r.Status != StatusFailed || r.Error != msgInterrupted || r.Retryable || calls != 0 {
		t.Fatalf("interrupted: %+v, %v, calls %d", r, err, calls)
	}
	// Asking again gets the same honest answer, still without running.
	r, err = ex.Execute(ctx, f.a.asOwner(), "once_only", "crashed-once1", json.RawMessage(`{}`))
	if err != nil || r.Status != StatusFailed || !r.Replayed || calls != 0 {
		t.Fatalf("interrupted again: %+v, %v", r, err)
	}

	crash("once_only", "still-runs-01", json.RawMessage(`{}`), false, now.Add(time.Hour))
	if _, err := ex.Execute(ctx, f.a.asOwner(), "once_only", "still-runs-01", json.RawMessage(`{}`)); !errors.Is(err, ErrInProgress) {
		t.Errorf("live lease: %v", err)
	}
}

// Cancelling a running request wins over its late result, and failures
// are stored honestly: an unverifiable result is not success, a tool's
// internal error is not shown, and a retryable failure runs again.
func TestCancelAndFailures(t *testing.T) {
	f := newFixture(t, "aum_cancel")
	ctx := context.Background()
	hold := make(chan struct{})
	started := make(chan struct{}, 1)
	flaky := 0
	tools := []Tool{
		{
			Name: "slow_draft", Tier: TierDraft,
			Authorize: func(context.Context, Actor) error { return nil },
			Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
				started <- struct{}{}
				<-hold
				return json.RawMessage(`{"draft":1}`), nil
			},
			Verify: func(context.Context, Actor, json.RawMessage) error { return nil },
		},
		{
			Name: "unverifiable", Tier: TierDraft,
			Authorize: func(context.Context, Actor) error { return nil },
			Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"draft":2}`), nil
			},
			Verify: func(context.Context, Actor, json.RawMessage) error { return errors.New("draft 2 not found") },
		},
		{
			Name: "flaky_read", Tier: TierRead, Rerunnable: true,
			Authorize: func(context.Context, Actor) error { return nil },
			Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
				flaky++
				if flaky == 1 {
					return nil, errors.New("connection reset by peer at 10.0.0.7")
				}
				return json.RawMessage(`{"ok":true}`), nil
			},
		},
		{
			Name: "owner_only", Tier: TierRead,
			Authorize: func(_ context.Context, a Actor) error {
				if a.Role != domain.RoleOwner {
					return errors.New("no")
				}
				return nil
			},
			Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{}`), nil
			},
		},
	}
	ex := f.executor(t, tools...)

	done := make(chan Result, 1)
	go func() {
		r, err := ex.Execute(ctx, f.a.asMember(), "slow_draft", "cancel-me-001", json.RawMessage(`{}`))
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	<-started
	c, err := ex.Cancel(ctx, f.a.asMember(), "cancel-me-001")
	if err != nil || c.Status != StatusCancelled {
		t.Fatalf("cancel: %+v, %v", c, err)
	}
	close(hold)
	r := <-done
	if r.Status != StatusCancelled || r.Verified || len(r.Output) != 0 {
		t.Errorf("late result overwrote the cancellation: %+v", r)
	}
	if got := f.events(t, f.a.ws, r.ExecutionID); got != "started,cancelled,late_result" {
		t.Errorf("events = %s", got)
	}
	// Cancelling a finished request changes nothing.
	if c, err := ex.Cancel(ctx, f.a.asOwner(), "cancel-me-001"); err != nil || c.Status != StatusCancelled {
		t.Errorf("cancel again: %+v, %v", c, err)
	}

	u, err := ex.Execute(ctx, f.a.asOwner(), "unverifiable", "unverified-01", json.RawMessage(`{}`))
	if err != nil || u.Status != StatusFailed || u.Verified || u.Error != msgUnverified {
		t.Errorf("unverified result: %+v, %v", u, err)
	}

	fl, err := ex.Execute(ctx, f.a.asOwner(), "flaky_read", "flaky-key-001", json.RawMessage(`{}`))
	if err != nil || fl.Status != StatusFailed || !fl.Retryable || fl.Error != msgInternal || strings.Contains(fl.Error, "10.0.0.7") {
		t.Errorf("internal failure: %+v, %v", fl, err)
	}
	fl, err = ex.Execute(ctx, f.a.asOwner(), "flaky_read", "flaky-key-001", json.RawMessage(`{}`))
	if err != nil || fl.Status != StatusSucceeded || fl.Attempts != 2 || fl.Replayed {
		t.Errorf("retry: %+v, %v", fl, err)
	}

	if _, err := ex.Execute(ctx, f.a.asMember(), "owner_only", "member-try-01", json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("member ran an owner tool: %v", err)
	}
	for _, bad := range []struct {
		tool, key, input string
		want             error
	}{
		{"no_such_tool", "unknown-tool1", `{}`, ErrUnknownTool},
		{"owner_only", "short", `{}`, ErrBadKey},
		{"owner_only", "array-input1", `[1]`, ErrBadInput},
	} {
		if _, err := ex.Execute(ctx, f.a.asOwner(), bad.tool, bad.key, json.RawMessage(bad.input)); !errors.Is(err, bad.want) {
			t.Errorf("%s/%s: %v, want %v", bad.tool, bad.key, err, bad.want)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE idempotency_key IN ('member-try-01', 'unknown-tool1', 'array-input1')`); n != 0 {
		t.Errorf("refused requests left %d records", n)
	}
}

// A key belongs to the person who made the request: nobody else can replay
// it and receive the stored output, and only an owner or admin may read
// the status of someone else's request.
func TestReplayBoundToRequester(t *testing.T) {
	f := newFixture(t, "aum_requester")
	ctx := context.Background()
	calls := 0
	report := Tool{
		Name: "role_report", Tier: TierRead,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(_ context.Context, a Actor, _ json.RawMessage) (json.RawMessage, error) {
			calls++
			return json.RawMessage(fmt.Sprintf(`{"seen_as":%q}`, a.Role)), nil
		},
	}
	ex := f.executor(t, report)
	in := json.RawMessage(`{}`)

	first, err := ex.Execute(ctx, f.a.asOwner(), "role_report", "owner-key-0001", in)
	if err != nil || first.Status != StatusSucceeded || first.Replayed || !strings.Contains(string(first.Output), domain.RoleOwner) {
		t.Fatalf("owner run: %+v, %v", first, err)
	}
	before := f.events(t, f.a.ws, first.ExecutionID)

	// A member with the same tool, input and key gets no output.
	got, err := ex.Execute(ctx, f.a.asMember(), "role_report", "owner-key-0001", in)
	if !errors.Is(err, ErrKeyReused) || len(got.Output) != 0 || got.ExecutionID != 0 {
		t.Errorf("member replay: %+v, %v", got, err)
	}
	if calls != 1 {
		t.Errorf("tool ran %d times, want 1", calls)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key = 'owner-key-0001'`, f.a.ws); n != 1 {
		t.Errorf("%d executions for the key, want 1", n)
	}
	if after := f.events(t, f.a.ws, first.ExecutionID); after != before {
		t.Errorf("events changed from %s to %s", before, after)
	}

	// The owner replaying their own request still gets the stored result.
	again, err := ex.Execute(ctx, f.a.asOwner(), "role_report", "owner-key-0001", in)
	if err != nil || !again.Replayed || again.ExecutionID != first.ExecutionID || string(again.Output) != string(first.Output) {
		t.Errorf("owner replay: %+v, %v", again, err)
	}

	// Status: a member cannot read the owner's request; it looks like a
	// key that does not exist.
	if _, err := ex.Status(ctx, f.a.asMember(), "owner-key-0001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("member read the owner's status: %v", err)
	}
	if st, err := ex.Status(ctx, f.a.asOwner(), "owner-key-0001"); err != nil || st.ExecutionID != first.ExecutionID {
		t.Errorf("owner read own status: %+v, %v", st, err)
	}

	// The owner may read a member's request; the member may read their own.
	mine, err := ex.Execute(ctx, f.a.asMember(), "role_report", "member-key-001", in)
	if err != nil || mine.Status != StatusSucceeded {
		t.Fatalf("member run: %+v, %v", mine, err)
	}
	if st, err := ex.Status(ctx, f.a.asOwner(), "member-key-001"); err != nil || st.ExecutionID != mine.ExecutionID {
		t.Errorf("owner read the member's status: %+v, %v", st, err)
	}
	if st, err := ex.Status(ctx, f.a.asMember(), "member-key-001"); err != nil || st.ExecutionID != mine.ExecutionID {
		t.Errorf("member read own status: %+v, %v", st, err)
	}
	// And the owner cannot replay the member's request either.
	if _, err := ex.Execute(ctx, f.a.asOwner(), "role_report", "member-key-001", in); !errors.Is(err, ErrKeyReused) {
		t.Errorf("owner replay of a member's key: %v", err)
	}
	if calls != 2 {
		t.Errorf("tool ran %d times, want 2", calls)
	}
}

// Cancel answers a member who asks about someone else's key exactly as it
// answers for a key that does not exist, so the key's existence is not
// revealed; the person who made the request can still cancel it.
func TestCancelOthersKeyLooksMissing(t *testing.T) {
	f := newFixture(t, "aum_cancel_hidden")
	ctx := context.Background()
	hold := make(chan struct{})
	started := make(chan struct{}, 1)
	slow := Tool{
		Name: "slow_hold", Tier: TierRead,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(ctx context.Context, _ Actor, _ json.RawMessage) (json.RawMessage, error) {
			started <- struct{}{}
			select {
			case <-hold:
			case <-ctx.Done():
			}
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	ex := f.executor(t, slow)

	// A second member of shop A, so that one member cancels another's key.
	accounts := repository.NewAccountRepository(repository.New(f.pool))
	other, err := accounts.UpsertUser(ctx, "member2@shop-a.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, f.a.ws, other.ID); err != nil {
		t.Fatal(err)
	}
	asOther := Actor{WorkspaceID: f.a.ws, UserID: other.ID, Role: domain.RoleMember}

	done := make(chan Result, 1)
	go func() {
		r, _ := ex.Execute(ctx, asOther, "slow_hold", "others-run-001", json.RawMessage(`{}`))
		done <- r
	}()
	<-started

	// Member A, and another tenant's owner, are told the key is not found,
	// the same as for a key nobody made.
	_, missing := ex.Cancel(ctx, f.a.asMember(), "never-made-001")
	if !errors.Is(missing, ErrNotFound) {
		t.Fatalf("missing key: %v", missing)
	}
	for name, who := range map[string]Actor{"member": f.a.asMember(), "other tenant": f.b.asOwner()} {
		c, err := ex.Cancel(ctx, who, "others-run-001")
		if !errors.Is(err, ErrNotFound) || err.Error() != missing.Error() || c.ExecutionID != 0 {
			t.Errorf("%s cancelling another's key: %+v, %v", name, c, err)
		}
	}
	if st, err := ex.Status(ctx, f.a.asOwner(), "others-run-001"); err != nil || st.Status != StatusRunning {
		t.Errorf("run disturbed: %+v, %v", st, err)
	}

	// The person who made the request can cancel it.
	c, err := ex.Cancel(ctx, asOther, "others-run-001")
	if err != nil || c.Status != StatusCancelled {
		t.Errorf("requester cancel: %+v, %v", c, err)
	}
	close(hold)
	<-done
}
