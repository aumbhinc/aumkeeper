package aum

// What the independent review of #1212 and #1213 found: a page read while
// work is recorded, long lists, long records, clocks that skip midnight, an
// assignment moved to someone else, and what the data download says.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/export"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// beforeEntries runs do once, just before a query reads the entries: that
// is, between the two reads of a list.
type beforeEntries struct{ do func() }

func (b *beforeEntries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if b.do != nil && strings.Contains(q.SQL, "FROM influencer_contributions WHERE") {
		do := b.do
		b.do = nil
		do()
	}
	return ctx
}
func (*beforeEntries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Work recorded while the owner's page is being read is no sign of
// tampering.
func TestListIsIntactWhileWorkIsBeingRecorded(t *testing.T) {
	f := newFixture(t, "aum_assignment_snapshot")
	ctx := context.Background()
	s := f.assignments(f.executor(t))
	ana := f.register(t, "ana@helpers.example")
	id := f.assign(t, s, ana, "snapshot", true)

	hook := &beforeEntries{}
	cfg := f.pool.Config()
	cfg.ConnConfig.Tracer = hook
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	page := &Assignments{Exec: s.Exec, Store: NewPGStore(traced)}

	recorded := false
	hook.do = func() {
		recorded = true
		if err := s.Deliver(ctx, ana.ID, id, 1, "Done meanwhile", 1); err != nil {
			t.Error(err)
		}
	}
	a := f.newest(t, page)
	if !recorded {
		t.Fatal("nothing was recorded between the reads")
	}
	if err := VerifyLedger(a); err != nil {
		t.Errorf("a false alarm: %v", err)
	}
	if a = f.newest(t, page); len(a.Entries) != 2 || VerifyLedger(a) != nil {
		t.Errorf("read again: %d entries, %v", len(a.Entries), VerifyLedger(a))
	}
}

// However many others there are, an open assignment shows on both sides, so
// both can end it; and one business's invitations never hide another's.
func TestOpenAssignmentsAlwaysShow(t *testing.T) {
	f := newFixture(t, "aum_assignment_limits")
	ctx := context.Background()
	s := f.assignments(f.executor(t))
	ana := f.register(t, "ana@helpers.example")
	active := f.assign(t, s, ana, "active", true, ToolRecordSale)
	waiting := f.assign(t, s, f.register(t, "ben@helpers.example"), "waiting", false)
	if err := s.Create(ctx, f.b.asOwner(), assignmentInput("from-b", ana.Email)); err != nil {
		t.Fatal(err)
	}
	fromB := int64(f.count(t, `SELECT max(id) FROM influencer_assignments`))
	add := func(status string, n int) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `INSERT INTO influencer_assignments
			(workspace_id, request_key, created_by, invited_email, specialist_id, title, scope, deliverables, tools, ends_on, ends_at, status, ended_at, ended_by, created_at)
			SELECT workspace_id, $2 || lpad(n::text, 16, '0'), created_by, invited_email, CASE WHEN $2 = 'ended' THEN specialist_id END, title, scope, deliverables,
				'{}', ends_on, ends_at, $2, CASE WHEN $2 = 'ended' THEN NOW() END, CASE WHEN $2 = 'ended' THEN 'owner' ELSE '' END, created_at
			FROM influencer_assignments, generate_series(1, $3::int) n WHERE id = $1`, active, status, n); err != nil {
			t.Fatal(err)
		}
	}
	add("ended", MaxFinishedAssignments+20)
	add("invited", MaxFinishedAssignments+20)

	ids := func(list []Assignment, err error) (ids []int64, by map[string]int) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		by = map[string]int{}
		for _, a := range list {
			ids = append(ids, a.ID)
			by[fmt.Sprint(a.State(time.Now()), " in ", a.WorkspaceID)]++
		}
		return ids, by
	}
	list, by := ids(s.List(ctx, f.a.asOwner()))
	if !slices.Contains(list, active) || !slices.Contains(list, waiting) || by[fmt.Sprint("ended in ", f.a.ws)] != MaxFinishedAssignments {
		t.Errorf("the owner's list hides open work, or has the wrong length: %v", by)
	}
	mine, by := ids(s.Mine(ctx, ana.ID))
	if !slices.Contains(mine, active) || !slices.Contains(mine, fromB) {
		t.Errorf("the influencer's list hides the active one or the other business's: %v", by)
	}
	if by[fmt.Sprint("invited in ", f.a.ws)] != MaxInvitationsShown || by["ended in 0"] != MaxFinishedAssignments {
		t.Errorf("the influencer's list: %v", by)
	}
}

// A record stops growing with a plain message. The influencer's entries stop
// first, so the owner can always answer, and ending and rating always work.
func TestContributionRecordHasAnEnd(t *testing.T) {
	f := newFixture(t, "aum_assignment_cap")
	ctx := context.Background()
	s := f.assignments(f.executor(t))
	ana := f.register(t, "ana@helpers.example")
	id := f.assign(t, s, ana, "cap", true)
	seen := 1
	for ; ; seen++ {
		if err := s.Deliver(ctx, ana.ID, id, 1, "Again", seen); AssignmentProblem(err) != "" {
			break
		} else if err != nil || seen > MaxEntries {
			t.Fatalf("delivery at %d entries: %v", seen, err)
		}
	}
	if seen != maxDeliveryEntries {
		t.Errorf("deliveries stopped at %d entries", seen)
	}
	for ; ; seen++ {
		if err := s.Review(ctx, f.a.asOwner(), id, 1, seen%2 == 0, "No", seen); AssignmentProblem(err) != "" {
			break
		} else if err != nil || seen > MaxEntries {
			t.Fatalf("decision at %d entries: %v", seen, err)
		}
	}
	if seen != MaxEntries {
		t.Errorf("decisions stopped at %d entries", seen)
	}
	if err := errors.Join(s.End(ctx, f.a.asOwner(), id), s.Rate(ctx, f.a.asOwner(), id, 3, seen+1)); err != nil {
		t.Error(err)
	}
	if err := VerifyLedger(f.newest(t, s)); err != nil {
		t.Error(err)
	}
}

// Santiago's clocks go from 5 Sep 2026 23:59:59 (UTC-4) to 6 Sep 01:00
// (UTC-3). The last day is 5 Sep to its end, 04:00 UTC.
func TestAssignmentEndsWhenMidnightIsSkipped(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	in := assignmentInput("santiago", "ana@helpers.example")
	in.Location, in.EndsOn = loc, time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC)
	a, err := (&Assignments{Exec: &Executor{}}).check(in, time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC); !a.EndsAt.Equal(want) {
		t.Errorf("ends at %s, want %s", a.EndsAt, want)
	}
}

// The record belongs to the person who accepted, at the time they did.
func TestLedgerNoticesAnAssignmentMovedToSomeoneElse(t *testing.T) {
	f := newFixture(t, "aum_assignment_moved")
	ctx := context.Background()
	s := f.assignments(f.executor(t))
	ana, ben := f.register(t, "ana@helpers.example"), f.register(t, "ben@helpers.example")
	id := f.assign(t, s, ana, "moved", true)
	set := func(column string, v any) error {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `UPDATE influencer_assignments SET `+column+` = $2 WHERE id = $1`, id, v); err != nil {
			t.Fatal(err)
		}
		return VerifyLedger(f.newest(t, s))
	}
	accepted := *f.newest(t, s).AcceptedAt
	if err := set("specialist_id", ben.ID); !errors.Is(err, ErrTampered) {
		t.Errorf("another person: %v", err)
	}
	if err := set("specialist_id", ana.ID); err != nil {
		t.Errorf("put back: %v", err)
	}
	if err := set("accepted_at", accepted.Add(-time.Hour)); !errors.Is(err, ErrTampered) {
		t.Errorf("another time: %v", err)
	}
	// An account that no longer exists is not tampering.
	set("accepted_at", accepted)
	if err := set("specialist_id", nil); err != nil {
		t.Errorf("a removed account: %v", err)
	}
}

type exportRows struct {
	file   string
	header []string
	rows   map[string][]map[string]string
}

func (e *exportRows) File(name string, header []string) error {
	e.file, e.header = name, header
	return nil
}

func (e *exportRows) Row(cells []string) error {
	row := map[string]string{}
	for i, c := range cells {
		row[e.header[i]] = c
	}
	e.rows[e.file] = append(e.rows[e.file], row)
	return nil
}

// The data download says what the page says: the influencer ended it, not
// that they withdrew their registration.
func TestExportDoesNotRevealAWithdrawal(t *testing.T) {
	f := newFixture(t, "aum_assignment_export")
	ctx := context.Background()
	s := f.assignments(f.executor(t))
	ana := f.register(t, "ana@helpers.example")
	f.assign(t, s, ana, "export", true)
	if err := repository.WithdrawInfluencer(ctx, f.pool, ana.ID, func(ctx context.Context, tx pgx.Tx) error { return s.EndForWithdrawal(ctx, tx, ana.ID) }); err != nil {
		t.Fatal(err)
	}
	out := &exportRows{rows: map[string][]map[string]string{}}
	if err := repository.ExportWorkspace(ctx, repository.New(f.pool), f.a.ws, export.Access{Owner: true}, out); err != nil {
		t.Fatal(err)
	}
	got := out.rows["influencer_assignments"]
	if len(got) != 1 || got[0]["ended_by"] != EndedByInfluencer {
		t.Errorf("exported %v", got)
	}
	for file, rows := range out.rows {
		if strings.Contains(fmt.Sprint(rows), EndedByWithdrawal) {
			t.Errorf("%s says they withdrew", file)
		}
	}
}
