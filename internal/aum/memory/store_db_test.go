package memory

// The memory store against a real database: tenant isolation, private
// memories, roles, review, correction with provenance, deletion and
// retention (#642). Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// memPool gives the test its own schema with every migration applied.
func memPool(t *testing.T, schema string) *pgxpool.Pool {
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

// biz is one business with an owner, an admin and a member.
type biz struct {
	ws                   int
	owner, admin, member Actor
}

type memFixture struct {
	pool  *pgxpool.Pool
	store *Store
	a, b  biz
	now   time.Time
}

func newMemFixture(t *testing.T, schema string) *memFixture {
	t.Helper()
	ctx := context.Background()
	pool := memPool(t, schema)
	accounts := repository.NewAccountRepository(repository.New(pool))
	f := &memFixture{pool: pool, store: NewStore(pool), now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}
	mk := func(name string) biz {
		owner, err := accounts.UpsertUser(ctx, "owner@"+name+".example")
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		b := biz{ws: ws.ID, owner: Actor{WorkspaceID: ws.ID, UserID: owner.ID}}
		for _, r := range []string{"admin", "member"} {
			u, err := accounts.UpsertUser(ctx, r+"@"+name+".example")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`,
				ws.ID, u.ID, r); err != nil {
				t.Fatal(err)
			}
			if r == "admin" {
				b.admin = Actor{WorkspaceID: ws.ID, UserID: u.ID}
			} else {
				b.member = Actor{WorkspaceID: ws.ID, UserID: u.ID}
			}
		}
		return b
	}
	f.a, f.b = mk("alpha"), mk("bravo")
	return f
}

func (f *memFixture) remember(t *testing.T, a Actor, n New) Memory {
	t.Helper()
	if n.Source == "" {
		n.Source = SourcePerson
	}
	if n.Kind == "" {
		n.Kind = KindPolicy
	}
	m, err := f.store.Remember(context.Background(), a, n, f.now)
	if err != nil {
		t.Fatalf("remember %q: %v", n.Content, err)
	}
	return m
}

func contents(ms []Memory) string {
	var s []string
	for _, m := range ms {
		s = append(s, m.Content)
	}
	return strings.Join(s, "|")
}

// No call made as one business reads, changes or deletes another's
// memory, even with a guessed id or a forged workspace.
func TestMemoryCrossTenantIsolation(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_tenants")
	secretA := f.remember(t, f.a.owner, New{Content: "Alpha supplier margin is 42%"})
	privA := f.remember(t, f.a.member, New{Content: "Alpha member private note", Private: true})
	f.remember(t, f.b.owner, New{Content: "Bravo opens at 8"})

	for _, ms := range [][]Memory{
		must(f.store.List(ctx, f.b.owner)),
		must(f.store.Retrieve(ctx, f.b.owner, MaxRetrieve, f.now)),
		must(f.store.List(ctx, f.b.member)),
	} {
		if got := contents(ms); strings.Contains(got, "Alpha") || got != "Bravo opens at 8" {
			t.Fatalf("bravo sees %q", got)
		}
	}
	for _, id := range []int64{secretA.ID, privA.ID} {
		if _, err := f.store.Get(ctx, f.b.owner, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("get %d across tenants: %v", id, err)
		}
		if _, err := f.store.History(ctx, f.b.owner, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("history %d across tenants: %v", id, err)
		}
		if _, err := f.store.Correct(ctx, f.b.owner, id, "hijacked", f.now); !errors.Is(err, ErrNotFound) {
			t.Errorf("correct %d across tenants: %v", id, err)
		}
		if _, err := f.store.Confirm(ctx, f.b.owner, id, f.now); !errors.Is(err, ErrNotFound) {
			t.Errorf("confirm %d across tenants: %v", id, err)
		}
		if _, err := f.store.Forget(ctx, f.b.owner, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("forget %d across tenants: %v", id, err)
		}
	}
	// A forged actor: bravo's owner claiming alpha's workspace is not a
	// member there.
	forged := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.UserID}
	if _, err := f.store.List(ctx, forged); !errors.Is(err, ErrDenied) {
		t.Errorf("list with forged workspace: %v", err)
	}
	if _, err := f.store.Remember(ctx, forged, New{Kind: KindPolicy, Content: "planted", Source: SourcePerson}, f.now); !errors.Is(err, ErrDenied) {
		t.Errorf("remember with forged workspace: %v", err)
	}
	if _, err := f.store.ForgetPerson(ctx, f.b.owner, f.a.member.UserID); err != nil {
		t.Fatal(err)
	}
	// Alpha's data is untouched.
	got := contents(must(f.store.List(ctx, f.a.member)))
	if got != "Alpha member private note|Alpha supplier margin is 42%" {
		t.Fatalf("alpha's memories changed: %q", got)
	}
	var planted int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM aum_memories WHERE content IN ('hijacked', 'planted')`).Scan(&planted); err != nil || planted != 0 {
		t.Fatalf("cross-tenant write landed: %d, %v", planted, err)
	}
}

// Private memories are seen only by their person, even by the owner.
func TestMemoryPrivateToPerson(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_private")
	p := f.remember(t, f.a.member, New{Kind: KindPreference, Content: "Call me Sam", Private: true})
	shared := f.remember(t, f.a.owner, New{Content: "No discounts above 20%"})

	if got := contents(must(f.store.Retrieve(ctx, f.a.member, 0, f.now))); got != "No discounts above 20%|Call me Sam" {
		t.Fatalf("member retrieves %q", got)
	}
	for _, other := range []Actor{f.a.owner, f.a.admin} {
		if got := contents(must(f.store.Retrieve(ctx, other, 0, f.now))); got != "No discounts above 20%" {
			t.Fatalf("user %d retrieves %q", other.UserID, got)
		}
		if _, err := f.store.Get(ctx, other, p.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("user %d reads another's private memory: %v", other.UserID, err)
		}
		if _, err := f.store.Forget(ctx, other, p.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("user %d forgets another's private memory: %v", other.UserID, err)
		}
	}
	if m := must(f.store.Get(ctx, f.a.member, shared.ID)); m.Private() {
		t.Fatal("shared memory reported as private")
	}
}

// Members cannot write business-wide memory; owners and admins can. A
// removed member loses access at once.
func TestMemoryRoles(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_roles")
	if _, err := f.store.Remember(ctx, f.a.member, New{Kind: KindPolicy, Content: "Free shipping", Source: SourcePerson}, f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("member wrote shared memory: %v", err)
	}
	fromAdmin := f.remember(t, f.a.admin, New{Content: "Close at 6 on Fridays"})
	if _, err := f.store.Correct(ctx, f.a.member, fromAdmin.ID, "Close at 9", f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("member corrected shared memory: %v", err)
	}
	if _, err := f.store.Forget(ctx, f.a.member, fromAdmin.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("member forgot shared memory: %v", err)
	}
	if _, err := f.store.ForgetPerson(ctx, f.a.admin, f.a.member.UserID); !errors.Is(err, ErrDenied) {
		t.Fatalf("admin erased another person's memories: %v", err)
	}
	f.remember(t, f.a.member, New{Content: "My shift notes", Private: true})
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`,
		f.a.ws, f.a.member.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Retrieve(ctx, f.a.member, 0, f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("removed member still retrieves: %v", err)
	}
	if _, err := f.store.Remember(ctx, f.a.member, New{Kind: KindPolicy, Content: "x", Source: SourcePerson, Private: true}, f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("removed member still writes: %v", err)
	}
	if _, err := f.store.Retrieve(ctx, Actor{}, 0, f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("empty actor: %v", err)
	}
}

// What Aum proposes is reviewable but unused until a person confirms it.
// A correction keeps the old version as provenance; forgetting deletes the
// whole chain.
func TestMemoryReviewCorrectForget(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_review")
	prop := f.remember(t, f.a.member, New{Kind: KindObjective, Content: "Grow online sales 10%", Source: SourceAum,
		SourceRef: "conversation:17"})
	if prop.Status != StatusProposed || prop.Private() || prop.CreatedBy != f.a.member.UserID {
		t.Fatalf("proposal = %+v", prop)
	}
	if got := contents(must(f.store.Retrieve(ctx, f.a.owner, 0, f.now))); got != "" {
		t.Fatalf("unconfirmed proposal retrieved: %q", got)
	}
	if got := contents(must(f.store.List(ctx, f.a.owner))); got != "Grow online sales 10%" {
		t.Fatalf("proposal not listed for review: %q", got)
	}
	if _, err := f.store.Confirm(ctx, f.a.member, prop.ID, f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("member confirmed shared memory: %v", err)
	}
	conf := must(f.store.Confirm(ctx, f.a.owner, prop.ID, f.now.Add(time.Minute)))
	if conf.Status != StatusActive {
		t.Fatalf("confirm: %+v", conf)
	}

	later := f.now.Add(time.Hour)
	fixed := must(f.store.Correct(ctx, f.a.owner, prop.ID, "Grow online sales 15%", later))
	if fixed.Supersedes != prop.ID || fixed.Source != SourcePerson || fixed.SourceRef != "conversation:17" ||
		fixed.CreatedBy != f.a.owner.UserID || fixed.Kind != KindObjective {
		t.Fatalf("correction provenance = %+v", fixed)
	}
	if _, err := f.store.Correct(ctx, f.a.owner, prop.ID, "again", later); !errors.Is(err, ErrInvalid) {
		t.Fatalf("corrected a superseded version: %v", err)
	}
	if got := contents(must(f.store.Retrieve(ctx, f.a.owner, 0, later))); got != "Grow online sales 15%" {
		t.Fatalf("after correction retrieves %q", got)
	}
	fixed2 := must(f.store.Correct(ctx, f.a.admin, fixed.ID, "Grow online sales 20%", later.Add(time.Minute)))
	hist := must(f.store.History(ctx, f.a.member, fixed2.ID))
	if got := contents(hist); got != "Grow online sales 20%|Grow online sales 15%|Grow online sales 10%" {
		t.Fatalf("history = %q", got)
	}
	if hist[2].Source != SourceAum || hist[1].Status != StatusSuperseded {
		t.Fatalf("history provenance lost: %+v", hist)
	}

	n, err := f.store.Forget(ctx, f.a.owner, fixed2.ID)
	if err != nil || n != 3 {
		t.Fatalf("forget deleted %d, %v; want the 3 versions", n, err)
	}
	var left int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM aum_memories WHERE workspace_id = $1`, f.a.ws).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows left after forget, %v", left, err)
	}
	if _, err := f.store.Correct(ctx, f.a.owner, fixed2.ID, "x", later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("correct after forget: %v", err)
	}
}

// Expired memories are not retrieved and the retention job deletes them;
// erasing a person removes only their private memories.
func TestMemoryRetentionAndErasure(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_retention")
	soon := f.now.Add(24 * time.Hour)
	f.remember(t, f.a.owner, New{Content: "Holiday hours this week", ExpiresAt: &soon})
	f.remember(t, f.a.owner, New{Content: "Permanent policy"})
	f.remember(t, f.b.owner, New{Content: "Bravo promo", ExpiresAt: &soon})
	f.remember(t, f.a.member, New{Content: "Member note one", Private: true})
	f.remember(t, f.a.member, New{Kind: KindProject, Content: "Member note two", Private: true})
	f.remember(t, f.a.admin, New{Content: "Admin note", Private: true})

	after := soon.Add(time.Second)
	if got := contents(must(f.store.Retrieve(ctx, f.a.owner, 0, after))); got != "Permanent policy" {
		t.Fatalf("expired memory retrieved: %q", got)
	}
	n, err := f.store.PurgeExpired(ctx, after)
	if err != nil || n != 2 {
		t.Fatalf("purge removed %d, %v; want 2", n, err)
	}
	if n, err := f.store.PurgeExpired(ctx, after); err != nil || n != 0 {
		t.Fatalf("second purge removed %d, %v", n, err)
	}

	if n, err := f.store.ForgetPerson(ctx, f.a.owner, f.a.member.UserID); err != nil || n != 2 {
		t.Fatalf("owner erased %d, %v; want 2", n, err)
	}
	if n, err := f.store.ForgetPerson(ctx, f.a.admin, f.a.admin.UserID); err != nil || n != 1 {
		t.Fatalf("admin erased own %d, %v; want 1", n, err)
	}
	if got := contents(must(f.store.List(ctx, f.a.owner))); got != "Permanent policy" {
		t.Fatalf("left after erasure: %q", got)
	}
}

// Retrieval is capped, and a full workspace refuses new memories.
func TestMemoryLimits(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_limits")
	if _, err := f.pool.Exec(ctx, `INSERT INTO aum_memories (workspace_id, kind, content, source, created_by, created_at)
		SELECT $1, 'outcome', 'note ' || g, 'person', $2, $3::timestamptz + g * interval '1 second'
		FROM generate_series(1, $4::int) g`, f.a.ws, f.a.owner.UserID, f.now, MaxPerWorkspace-1); err != nil {
		t.Fatal(err)
	}
	ms := must(f.store.Retrieve(ctx, f.a.owner, 1000, f.now.Add(time.Hour)))
	if len(ms) != MaxRetrieve || ms[0].Content != fmt.Sprintf("note %d", MaxPerWorkspace-1) {
		t.Fatalf("retrieved %d, first %q", len(ms), ms[0].Content)
	}
	if got := len(must(f.store.Retrieve(ctx, f.a.owner, 0, f.now.Add(time.Hour)))); got != DefaultRetrieve {
		t.Fatalf("default retrieve %d", got)
	}
	f.remember(t, f.a.owner, New{Content: "the last one"})
	if _, err := f.store.Remember(ctx, f.a.owner, New{Kind: KindPolicy, Content: "one too many", Source: SourcePerson}, f.now); !errors.Is(err, ErrFull) {
		t.Fatalf("full workspace accepted: %v", err)
	}
	// Another business is not affected by alpha's count.
	f.remember(t, f.b.owner, New{Content: "bravo still has room"})
}

// Forgetting any version removes the whole chain, later corrections
// included, and concurrent writers cannot pass the cap together.
func TestMemoryForgetOlderVersionAndAtomicCap(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_chain_cap")
	v1 := f.remember(t, f.a.owner, New{Kind: KindPolicy, Content: "Open at 8", Source: SourcePerson})
	v2 := must(f.store.Correct(ctx, f.a.owner, v1.ID, "Open at 9", f.now.Add(time.Minute)))
	v3 := must(f.store.Correct(ctx, f.a.owner, v2.ID, "Open at 10", f.now.Add(2*time.Minute)))
	if n, err := f.store.Forget(ctx, f.a.owner, v1.ID); err != nil || n != 3 {
		t.Fatalf("forgetting the oldest version deleted %d, %v; want 3", n, err)
	}
	if got := contents(must(f.store.Retrieve(ctx, f.a.owner, 0, f.now.Add(time.Hour)))); got != "" {
		t.Fatalf("a later version survived forgetting an earlier one: %q", got)
	}
	if _, err := f.store.Get(ctx, f.a.owner, v3.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("v3 after forget: %v", err)
	}

	// Fill alpha to one below the cap, then race many writers for the last slot.
	if _, err := f.pool.Exec(ctx, `INSERT INTO aum_memories (workspace_id, kind, content, source, created_by, created_at)
		SELECT $1, 'outcome', 'note ' || g, 'person', $2, $3::timestamptz
		FROM generate_series(1, $4::int) g`, f.a.ws, f.a.owner.UserID, f.now, MaxPerWorkspace-1); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var ok, full atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := f.store.Remember(ctx, f.a.owner, New{Kind: KindPolicy, Content: fmt.Sprintf("racer %d", i), Source: SourcePerson}, f.now)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrFull):
				full.Add(1)
			default:
				t.Errorf("racer %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 1 || full.Load() != 7 {
		t.Fatalf("%d writers passed the cap, %d refused; want 1 and 7", ok.Load(), full.Load())
	}
}

// One person's unreviewed suggestions cannot fill the business's memory.
func TestMemoryProposalsCappedPerPerson(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_proposals")
	for i := 0; i < MaxProposalsPerPerson; i++ {
		f.remember(t, f.a.member, New{Kind: KindPreference, Content: fmt.Sprintf("idea %d", i), Source: SourceAum})
	}
	if _, err := f.store.Remember(ctx, f.a.member, New{Kind: KindPreference, Content: "one more", Source: SourceAum}, f.now); !errors.Is(err, ErrFull) {
		t.Fatalf("proposal past the per-person cap: %v", err)
	}
	// Another person, and the owner's own words, still fit.
	f.remember(t, f.a.admin, New{Kind: KindPreference, Content: "admin idea", Source: SourceAum})
	f.remember(t, f.a.owner, New{Kind: KindPolicy, Content: "owner rule", Source: SourcePerson})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestObjectiveBasisAndRevision(t *testing.T) {
	f := newMemFixture(t, "mem_objective")
	ctx := context.Background()
	goal := New{Kind: KindObjective, Content: "Reach a 40% gross margin", Source: SourcePerson, Metric: MetricTargetMarginBps, MetricValue: 4000}

	// Only an owner or admin sets a goal for the whole business.
	if _, err := f.store.Remember(ctx, f.a.member, goal, f.now); !errors.Is(err, ErrDenied) {
		t.Fatalf("a member cannot set a shared goal: %v", err)
	}
	m, err := f.store.Remember(ctx, f.a.owner, goal, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if m.Basis != BasisStated || m.Metric != MetricTargetMarginBps || m.MetricValue != 4000 {
		t.Fatalf("stored = %+v", m)
	}
	got, ok, err := f.store.Objective(ctx, f.a.admin, MetricTargetMarginBps, f.now)
	if err != nil || !ok || got.ID != m.ID {
		t.Fatalf("objective = %+v ok=%v err=%v", got, ok, err)
	}

	// A private goal, a goal Aum proposed, an expired goal and the other
	// business's goal never count as this business's goal.
	private := goal
	private.Private, private.MetricValue = true, 9900
	if _, err := f.store.Remember(ctx, f.a.owner, private, f.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	proposed := goal
	proposed.Source, proposed.MetricValue = SourceAum, 9000
	prop, err := f.store.Remember(ctx, f.a.member, proposed, f.now.Add(2*time.Minute))
	if err != nil || prop.Status != StatusProposed {
		t.Fatalf("proposal = %+v, %v", prop, err)
	}
	expiring := goal
	expiring.MetricValue = 8800
	soon := f.now.Add(3 * time.Hour)
	expiring.ExpiresAt = &soon
	if _, err := f.store.Remember(ctx, f.a.owner, expiring, f.now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	other := goal
	other.MetricValue = 2500
	if _, err := f.store.Remember(ctx, f.b.owner, other, f.now.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	later := f.now.Add(6 * time.Hour)
	if got, ok, err := f.store.Objective(ctx, f.a.owner, MetricTargetMarginBps, later); err != nil || !ok || got.MetricValue != 4000 {
		t.Fatalf("after expiry the 40%% goal stands: %+v ok=%v err=%v", got, ok, err)
	}
	if got, _, _ := f.store.Objective(ctx, f.b.owner, MetricTargetMarginBps, f.now); got.MetricValue != 2500 {
		t.Fatalf("each business has its own goal: %+v", got)
	}
	if _, ok, err := f.store.Objective(ctx, Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.UserID}, MetricTargetMarginBps, f.now); ok || !errors.Is(err, ErrDenied) {
		t.Fatalf("a non-member gets nothing: ok=%v err=%v", ok, err)
	}

	// Correcting the goal keeps the old one as history and changes the
	// number and the basis; the metric itself cannot be changed.
	fixed, err := f.store.Revise(ctx, f.a.admin, m.ID, Revision{Content: "Reach 45%, I think", MetricValue: 4500, Basis: BasisAssumption}, f.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if fixed.MetricValue != 4500 || fixed.Basis != BasisAssumption || fixed.Metric != MetricTargetMarginBps || fixed.Supersedes != m.ID || fixed.Source != SourcePerson {
		t.Fatalf("revised = %+v", fixed)
	}
	if got, _, _ := f.store.Objective(ctx, f.a.owner, MetricTargetMarginBps, later); got.ID != fixed.ID {
		t.Fatalf("the corrected goal is the one in use: %+v", got)
	}
	if hist, err := f.store.History(ctx, f.a.owner, fixed.ID); err != nil || len(hist) != 2 || hist[1].MetricValue != 4000 {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	if _, err := f.store.Revise(ctx, f.a.owner, fixed.ID, Revision{Content: "x", MetricValue: 10000}, f.now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("100%% is not a goal: %v", err)
	}
	if _, err := f.store.Revise(ctx, f.a.owner, fixed.ID, Revision{Content: "x", Basis: "fact"}, f.now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown basis: %v", err)
	}
	// The database refuses a metric on anything but an objective.
	if _, err := f.pool.Exec(ctx, `UPDATE aum_memories SET kind = 'policy' WHERE id = $1`, fixed.ID); err == nil {
		t.Fatal("a policy cannot carry a margin goal")
	}
	// Correcting the old (superseded) version again is refused.
	if _, err := f.store.Revise(ctx, f.a.owner, m.ID, Revision{Content: "again"}, f.now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("already corrected: %v", err)
	}
}

// The hourly job deletes a memory a day after its last day, not on that
// day's evening in the Americas, and leaves the rest (#1517).
func TestMemoryRunRetention(t *testing.T) {
	f := newMemFixture(t, "aum_memory_run_retention")
	long, just := time.Now().Add(-retentionGrace-time.Hour), time.Now().Add(-time.Hour)
	// Remembered while each date was still ahead.
	add := func(content string, expires *time.Time) {
		t.Helper()
		if _, err := f.store.Remember(context.Background(), f.a.owner, New{Kind: KindProject, Source: SourcePerson, Content: content, ExpiresAt: expires}, time.Now().Add(-72*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	add("long past", &long)
	add("just past", &just)
	add("no end", nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.store.RunRetention(ctx, time.Hour)
		close(done)
	}()
	count := func(content string) int {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM aum_memories WHERE content = $1`, content).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(10 * time.Second); count("long past") != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the retention job did not purge an expired memory")
		}
	}
	cancel()
	<-done
	if count("just past") != 1 || count("no end") != 1 {
		t.Fatal("the retention job purged a memory it should keep")
	}
}

// Deleting expired memories touches nothing but memories: not the books, not
// sales or pay, not audit records or decisions, in this business or another
// (founder's condition 4 for #1517). Every table is compared, row for row.
func TestMemoryPurgeLeavesTheBooksAndAuditAlone(t *testing.T) {
	ctx := context.Background()
	f := newMemFixture(t, "aum_memory_purge_books")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, b := range []biz{f.a, f.b} {
		for _, q := range []string{
			`INSERT INTO customers (workspace_id, first_name) VALUES ($1, 'Carl')`,
			`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total) SELECT $1, 1, id, '2026-12-01', 'fulfilled', 5, 5 FROM customers WHERE workspace_id = $1`,
			`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount) SELECT $1, 1, id, '2026-12-01', '2026-12-31', 5 FROM orders WHERE workspace_id = $1`,
			`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method) SELECT $1, id, '2026-12-02', 2, 'cash' FROM invoices WHERE workspace_id = $1`,
			`INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side) VALUES ($1, 'T-1', 'Test cash', 1, 'debit'), ($1, 'T-4', 'Test sales', 4, 'credit')`,
			`INSERT INTO accounting_journals (workspace_id, entry_date, source_key) VALUES ($1, '2026-12-01', 'test:1')`,
			`INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents, credit_cents)
				SELECT $1, j.id, a.id, CASE a.code WHEN 'T-1' THEN 500 ELSE 0 END, CASE a.code WHEN 'T-4' THEN 500 ELSE 0 END
				FROM accounting_journals j JOIN accounting_accounts a ON a.workspace_id = j.workspace_id AND a.code IN ('T-1', 'T-4') WHERE j.workspace_id = $1 AND j.source_key = 'test:1'`,
			`UPDATE accounting_journals SET posted = true WHERE workspace_id = $1 AND source_key = 'test:1'`,
			`INSERT INTO payroll_runs (workspace_id, period_start, period_end, total_gross) VALUES ($1, '2026-12-01', '2026-12-07', 100)`,
			`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, amount) VALUES ($1, '2026-12-01', 'expense', 'Rent', 10)`,
			`INSERT INTO owner_decisions (workspace_id, id, kind, summary, status) VALUES ($1, 'test-1', 'test', 'Order more beans', 'approved')`,
			`INSERT INTO delegation_decisions (workspace_id, request_key, action_kind, scope, amount_cents, outcome, reason) VALUES ($1, 'test-1', 'test', '', 0, 'allowed', 'test')`,
		} {
			exec(q, b.ws)
		}
		past := f.now.Add(time.Hour)
		f.remember(t, b.owner, New{Content: "expired", ExpiresAt: &past})
		f.remember(t, b.owner, New{Content: "kept"})
	}

	rows, err := f.pool.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = current_schema() AND tablename <> 'aum_memories' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	type content struct {
		rows int
		sum  string
	}
	snapshot := func() map[string]content {
		t.Helper()
		out := make(map[string]content, len(tables))
		for _, name := range tables {
			var c content
			if err := f.pool.QueryRow(ctx, `SELECT count(*), COALESCE(md5(string_agg(r::text, '|' ORDER BY r::text)), '') FROM `+pgx.Identifier{name}.Sanitize()+` r`).Scan(&c.rows, &c.sum); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out[name] = c
		}
		return out
	}
	before := snapshot()
	for _, name := range []string{"orders", "invoices", "invoice_payments", "accounting_journals", "accounting_lines",
		"payroll_runs", "ledger_entries", "owner_decisions", "delegation_decisions", "audit_events"} {
		if before[name].rows < 2 {
			t.Fatalf("%s has %d rows, so this test would prove nothing about it", name, before[name].rows)
		}
	}
	if n, err := f.store.PurgeExpired(ctx, f.now.Add(48*time.Hour)); err != nil || n != 2 {
		t.Fatalf("purged %d, %v; want one memory in each business", n, err)
	}
	after := snapshot()
	for _, name := range tables {
		if after[name] != before[name] {
			t.Errorf("the purge changed %s: %d rows before, %d after", name, before[name].rows, after[name].rows)
		}
	}
	var kept int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM aum_memories WHERE content = 'kept'`).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("%d memories without a last day left, %v; want 2", kept, err)
	}
}
