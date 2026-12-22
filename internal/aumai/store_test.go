package aumai_test

// The incident lifecycle against a real database (#1201): open once,
// deduplicate, checkpoint critical incidents every two minutes, clear only
// when the records no longer show the problem, count recurrence, and let the
// founder acknowledge or close. Runs in a rolled-back transaction; skipped
// without TEST_DATABASE_URL (CI sets it).

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	migrations "aumkeeper/db"
	"aumkeeper/internal/aumai"
)

func TestIncidentLifecycle(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Only this test's incidents, whatever else the database holds.
	if _, err := tx.Exec(ctx, `DELETE FROM aum_incidents`); err != nil {
		t.Fatal(err)
	}

	var user, a, b int64
	if err := tx.QueryRow(ctx, `INSERT INTO users (email) VALUES ('aumai-founder@example.com') RETURNING id`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []*int64{&a, &b} {
		if err := tx.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ('Aum AI test', $1) RETURNING id`, user).Scan(ws); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	waiting := aumai.Finding{WorkspaceID: a, Code: aumai.OrdersWaiting, Evidence: map[string]int{"orders_waiting": 1}}
	stalled := aumai.Finding{WorkspaceID: b, Code: aumai.NoProgress, Evidence: map[string]int{"idle_hours": 80}}
	scope := []int64{a, b}

	sync := func(at time.Time, fs ...aumai.Finding) aumai.SyncResult {
		t.Helper()
		res, err := aumai.Sync(ctx, tx, fs, scope, at)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// First run opens both; the critical one gets its first checkpoint.
	res := sync(t0, waiting, stalled)
	if res.Opened != 2 || res.Seen != 0 || len(res.Checkpoints) != 1 {
		t.Fatalf("first run = %+v", res)
	}
	// One minute later: deduplicated, no new checkpoint yet.
	res = sync(t0.Add(time.Minute), waiting, stalled)
	if res.Opened != 0 || res.Seen != 2 || len(res.Checkpoints) != 0 {
		t.Fatalf("second run = %+v", res)
	}
	// Two minutes after the first checkpoint: another one.
	if res = sync(t0.Add(2*time.Minute), waiting, stalled); len(res.Checkpoints) != 1 {
		t.Fatalf("third run = %+v", res)
	}

	in, err := aumai.LoadInbox(ctx, tx, t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Action) != 2 || in.Metrics.Open != 2 || in.Metrics.Critical != 1 {
		t.Fatalf("inbox = %+v", in)
	}
	if in.Action[0].Code != aumai.OrdersWaiting || in.Action[0].Checkpoints != 2 {
		t.Errorf("critical first with 2 checkpoints, got %+v", in.Action[0])
	}

	// The founder acknowledges the stall; a second acknowledge changes nothing.
	var stallID int64
	for _, i := range in.Action {
		if i.Code == aumai.NoProgress {
			stallID = i.ID
		}
	}
	if err := aumai.Act(ctx, tx, stallID, "acknowledge", user, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := aumai.Act(ctx, tx, stallID, "acknowledge", user, t0.Add(3*time.Minute)); !errors.Is(err, aumai.ErrNoChange) {
		t.Errorf("second acknowledge: %v", err)
	}
	if err := aumai.Act(ctx, tx, stallID, "approve-everything", user, t0); !errors.Is(err, aumai.ErrNoChange) {
		t.Errorf("unknown action: %v", err)
	}

	// The orders are handled: the next run verifies it cleared. The stall
	// is still there and stays acknowledged.
	res = sync(t0.Add(10*time.Minute), stalled)
	if res.Cleared != 1 || res.Seen != 1 {
		t.Fatalf("clearing run = %+v", res)
	}
	// A workspace outside the run's scope is never cleared.
	if r, err := aumai.Sync(ctx, tx, nil, []int64{}, t0.Add(11*time.Minute)); err != nil || r.Cleared != 0 {
		t.Fatalf("out of scope: %+v %v", r, err)
	}

	// The problem comes back: a new incident, counted as a recurrence.
	if res = sync(t0.Add(20*time.Minute), waiting, stalled); res.Opened != 1 {
		t.Fatalf("recurrence run = %+v", res)
	}
	in, err = aumai.LoadInbox(ctx, tx, t0.Add(20*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if in.Metrics.Recurred7d != 1 || in.Metrics.Resolved7d != 1 || in.Metrics.MeanResolve != 10*time.Minute {
		t.Errorf("metrics = %+v", in.Metrics)
	}
	if len(in.Resolved) != 1 || in.Resolved[0].Resolution != "verified_cleared" {
		t.Errorf("resolved = %+v", in.Resolved)
	}

	// The founder closes the stall as an exception.
	if err := aumai.Act(ctx, tx, stallID, "close", user, t0.Add(21*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var status, resolution string
	if err := tx.QueryRow(ctx, `SELECT status, resolution FROM aum_incidents WHERE id = $1`, stallID).Scan(&status, &resolution); err != nil {
		t.Fatal(err)
	}
	if status != "resolved" || resolution != "founder_closed" {
		t.Errorf("closed stall = %s/%s", status, resolution)
	}

	// Review of #1203: the exception sticks while the stall persists. The
	// next runs open nothing, the inbox is unchanged and no recurrence is
	// counted.
	for _, m := range []int{22, 23} {
		if res = sync(t0.Add(time.Duration(m)*time.Minute), waiting, stalled); res.Opened != 0 || res.Held != 1 || res.Seen != 1 {
			t.Fatalf("run after close at +%dm = %+v", m, res)
		}
	}
	in, err = aumai.LoadInbox(ctx, tx, t0.Add(23*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Action)+len(in.Others) != 1 || in.Metrics.Open != 1 || in.Metrics.Recurred7d != 1 {
		t.Fatalf("inbox after close = action %d others %d metrics %+v", len(in.Action), len(in.Others), in.Metrics)
	}
	// A run without the stall lifts the exception; when it returns, that is
	// a new incident and a true recurrence.
	if res = sync(t0.Add(24*time.Minute), waiting); res.Opened != 0 || res.Held != 0 {
		t.Fatalf("stall gone = %+v", res)
	}
	if res = sync(t0.Add(25*time.Minute), waiting, stalled); res.Opened != 1 || res.Held != 0 {
		t.Fatalf("stall back = %+v", res)
	}
	in, err = aumai.LoadInbox(ctx, tx, t0.Add(25*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if in.Metrics.Open != 2 || in.Metrics.Recurred7d != 2 {
		t.Errorf("after the stall returned: %+v", in.Metrics)
	}
}

// Review of #1203: resolved incidents never crowd an action out of the
// inbox, and a business left out of a run gets no checkpoint, because the
// run didn't confirm it is still active.
func TestIncidentInboxOrderAndCheckpointScope(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM aum_incidents`); err != nil {
		t.Fatal(err)
	}
	var a, b int64
	for _, ws := range []*int64{&a, &b} {
		if err := tx.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ('Aum AI scope test') RETURNING id`).Scan(ws); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)

	// 500 critical incidents detected earlier and resolved recently (each
	// in its own workspace), then one open critical.
	if _, err := tx.Exec(ctx, `
		WITH ws AS (INSERT INTO workspaces (name) SELECT 'Aum AI resolved ' || g FROM generate_series(1, 500) g RETURNING id)
		INSERT INTO aum_incidents (workspace_id, code, severity, owner_kind, evidence, detected_at, last_seen_at, status, resolved_at, resolution)
		SELECT id, 'orders_waiting', 'critical', 'customer', '{}', $1::timestamptz - interval '3 hours', $1::timestamptz - interval '2 hours',
		       'resolved', $1::timestamptz - interval '1 hour', 'verified_cleared' FROM ws`, t0); err != nil {
		t.Fatal(err)
	}
	waiting := aumai.Finding{WorkspaceID: a, Code: aumai.OrdersWaiting, Evidence: map[string]int{"orders_waiting": 1}}
	if _, err := aumai.Sync(ctx, tx, []aumai.Finding{waiting}, []int64{a, b}, t0); err != nil {
		t.Fatal(err)
	}
	in, err := aumai.LoadInbox(ctx, tx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Action) != 1 || in.Action[0].WorkspaceID != a {
		t.Fatalf("the open critical incident must be in the inbox; action rows %d, resolved %d", len(in.Action), len(in.Resolved))
	}

	// Three minutes later a run examines only workspace b. Workspace a's
	// incident wasn't checked, so it gets no checkpoint.
	stalled := aumai.Finding{WorkspaceID: b, Code: aumai.NoProgress, Evidence: map[string]int{"idle_hours": 80}}
	res, err := aumai.Sync(ctx, tx, []aumai.Finding{stalled}, []int64{b}, t0.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Checkpoints) != 0 || res.Cleared != 0 {
		t.Fatalf("a run that didn't examine workspace a checkpointed or cleared it: %+v", res)
	}
	// When a is examined and still has the problem, the checkpoint comes.
	res, err = aumai.Sync(ctx, tx, []aumai.Finding{waiting, stalled}, []int64{a, b}, t0.Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Checkpoints) != 1 {
		t.Fatalf("examined and still active: want one checkpoint, got %+v", res)
	}
}
