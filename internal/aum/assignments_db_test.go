package aum

// Assignments (#1212, #1213) on a real database, through the real grant and
// executor code: no access before acceptance, none after the owner ends it,
// the influencer leaves, withdraws or the time runs out, and a contribution
// record that only grows and shows when it was changed.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

func (f *fixture) assignments(ex *Executor) *Assignments {
	return &Assignments{Exec: ex, Store: f.store}
}

// verify marks u's address as proved, as opening a sign-in link does.
func (f *fixture) verify(t *testing.T, u domain.User) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) register(t *testing.T, email string) domain.User {
	t.Helper()
	ctx := context.Background()
	u, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.RegisterInfluencer(ctx, f.pool, u.ID, domain.InfluencerInput{DisplayName: "Ana", Classification: "accountant"}); err != nil {
		t.Fatal(err)
	}
	f.verify(t, u)
	return u
}

// Nobody can see or accept an invitation with an address they never proved.
func TestAssignmentNeedsAProvedEmail(t *testing.T) {
	f := newFixture(t, "aum_assignment_proved")
	ctx := context.Background()
	s := f.assignments(f.engine(t, nil).Runner.(*Executor))
	u := f.register(t, "claimed@helpers.example")
	id := f.assign(t, s, u, "proved", false)
	if _, err := f.pool.Exec(ctx, `UPDATE users SET email_verified_at = NULL WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := s.Mine(ctx, u.ID); err != nil || len(list) != 0 {
		t.Fatalf("unproved address sees %d invitations, %v", len(list), err)
	}
	if err := s.Accept(ctx, u.ID, id, domain.AssignmentTermsVersion, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unproved address accepting: %v", err)
	}
	f.verify(t, u)
	if err := s.Accept(ctx, u.ID, id, domain.AssignmentTermsVersion, true); err != nil {
		t.Fatal(err)
	}
}

func assignmentInput(key, email string, tools ...string) AssignmentInput {
	return AssignmentInput{Key: "form-key-0000-" + key, Email: email, Title: "December books", Scope: "Check the December sales.",
		Deliverables: []string{"Checked sales list", "Questions for me"}, Tools: tools, EndsOn: time.Now().UTC().AddDate(0, 0, 7), Consent: true}
}

// assign creates an assignment for u in A and accepts it when accept is set.
func (f *fixture) assign(t *testing.T, s *Assignments, u domain.User, key string, accept bool, tools ...string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := s.Create(ctx, f.a.asOwner(), assignmentInput(key, u.Email, tools...)); err != nil {
		t.Fatal(err)
	}
	id := f.newest(t, s).ID
	if accept {
		if err := s.Accept(ctx, u.ID, id, domain.AssignmentTermsVersion, true); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func (f *fixture) newest(t *testing.T, s *Assignments) Assignment {
	t.Helper()
	list, err := s.List(context.Background(), f.a.asOwner())
	if err != nil || len(list) == 0 {
		t.Fatalf("list: %d, %v", len(list), err)
	}
	return list[0]
}

func TestAssignmentAccessStartsAtAcceptanceAndStopsWhenOwnerEndsIt(t *testing.T) {
	f := newFixture(t, "aum_assignment_access")
	ctx := context.Background()
	eng := f.engine(t, nil)
	ex := eng.Runner.(*Executor)
	s := f.assignments(ex)

	// Ana was on A's team and left a step queued there.
	ana := f.leaver(t, "ana@helpers.example")
	if err := repository.RegisterInfluencer(ctx, f.pool, ana.ID, domain.InfluencerInput{DisplayName: "Ana", Classification: "accountant"}); err != nil {
		t.Fatal(err)
	}
	f.verify(t, ana)
	obj, _, _, err := eng.Submit(ctx, Actor{WorkspaceID: f.a.ws, UserID: ana.ID}, "assign-obj-0001", Plan{Title: "Ring up after a check", Steps: []Step{
		{Ref: "ok", Approval: true},
		{Ref: "sale", Tool: ToolRecordSale, Input: saleInput(f.a.tea.ID, 1), After: []string{"ok"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if err := s.Create(ctx, f.a.asOwner(), assignmentInput("team", ana.Email)); AssignmentProblem(err) == "" {
		t.Fatalf("assigning a team member: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, ana.ID); err != nil {
		t.Fatal(err)
	}

	sell := func(key string) error {
		_, err := ex.Execute(ctx, Actor{WorkspaceID: f.a.ws, UserID: ana.ID, Role: domain.RoleOwner}, ToolRecordSale, key, saleInput(f.a.tea.ID, 1))
		return err
	}
	grants := func() int {
		return f.count(t, `SELECT count(*) FROM aum_access_grants WHERE workspace_id = $1`, f.a.ws)
	}

	// Only tools that accept influencers can be named.
	if err := s.Create(ctx, f.a.asOwner(), assignmentInput("bad-tool", ana.Email, "expense_review")); AssignmentProblem(err) == "" {
		t.Errorf("a tool influencers can't have was accepted: %v", err)
	}
	id := f.assign(t, s, ana, "one", false, ToolRecordSale)
	if err := sell("before-accept-1"); !errors.Is(err, ErrDenied) || grants() != 0 {
		t.Fatalf("before acceptance: %v, %d grants", err, grants())
	}
	if err := s.Accept(ctx, ana.ID, id, domain.AssignmentTermsVersion, false); AssignmentProblem(err) == "" {
		t.Errorf("accepted without agreeing: %v", err)
	}
	if err := s.Accept(ctx, ana.ID, id, "an-old-version", true); AssignmentProblem(err) == "" || grants() != 0 {
		t.Errorf("accepted other terms: %v, %d grants", err, grants())
	}
	for range 2 { // sent twice
		if err := s.Accept(ctx, ana.ID, id, domain.AssignmentTermsVersion, true); err != nil {
			t.Fatal(err)
		}
	}
	a := f.newest(t, s)
	if grants() != 1 || a.TermsVersion != domain.AssignmentTermsVersion || a.AcceptedAt == nil || len(a.Entries) != 1 {
		t.Fatalf("after accepting: %d grants, %+v", grants(), a)
	}
	if err := sell("during-assign-1"); err != nil {
		t.Fatalf("under the assignment: %v", err)
	}
	if n := f.newest(t, s).Facts().ToolRuns; n != 1 {
		t.Errorf("tool runs = %d", n)
	}
	// A's grant opens nothing in B.
	if _, err := ex.Execute(ctx, Actor{WorkspaceID: f.b.ws, UserID: ana.ID}, ToolRecordSale, "in-b-00000001", saleInput(f.b.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("in another business: %v", err)
	}

	for range 2 {
		if err := s.End(ctx, f.a.asOwner(), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := sell("after-end-0001"); !errors.Is(err, ErrDenied) {
		t.Errorf("after the owner ended it: %v", err)
	}
	// A request that passed the executor's check just before is refused by
	// the store, and a queued step is refused when it is dispatched.
	now := time.Now()
	if _, run, err := f.store.Begin(ctx, Start{WorkspaceID: f.a.ws, ActorID: ana.ID, Tool: ToolRecordSale, Key: "raced-the-end-1", InputHash: "x",
		Input: saleInput(f.a.tea.ID, 1), Now: now, LeaseUntil: now.Add(time.Minute), GrantID: a.GrantID}); run || !errors.Is(err, ErrDenied) {
		t.Errorf("a start that raced the end: run=%v %v", run, err)
	}
	if _, err := eng.Decide(ctx, f.a.asOwner(), obj.ID, "ok", true); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if o, tasks := f.status(t, eng, f.a.asOwner(), obj.ID); o.Status != ObjectiveFailed || taskByRef(tasks, "sale").Status != TaskFailed {
		t.Errorf("queued step after the end: %s, %+v", o.Status, taskByRef(tasks, "sale"))
	}
	if n := f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1 AND requested_by = $2`, f.a.ws, ana.ID); n != 1 {
		t.Errorf("%d runs, want the 1 made during the assignment", n)
	}
	a = f.newest(t, s)
	if a.State(now) != AssignmentEnded || a.EndedBy != EndedByOwner || len(a.Entries) != 2 || VerifyLedger(a) != nil {
		t.Errorf("after the end: %+v, %v", a, VerifyLedger(a))
	}
	if err := s.Accept(ctx, ana.ID, id, domain.AssignmentTermsVersion, true); !errors.Is(err, ErrAssignmentClosed) {
		t.Errorf("accepting again after the end: %v", err)
	}
}

func TestAssignmentExpiryWithdrawalAndLeavingStopAccess(t *testing.T) {
	f := newFixture(t, "aum_assignment_expiry")
	ctx := context.Background()
	ex := f.executor(t)
	s := f.assignments(ex)
	run := func(u domain.User, key string) error {
		_, err := ex.Execute(ctx, Actor{WorkspaceID: f.a.ws, UserID: u.ID}, ToolRecordSale, key, saleInput(f.a.tea.ID, 1))
		return err
	}

	// The last allowed day fits in one grant; a day more does not.
	eve := f.register(t, "eve@helpers.example")
	long := assignmentInput("long", eve.Email, ToolRecordSale)
	long.EndsOn = time.Now().UTC().AddDate(0, 0, MaxAssignmentDays)
	if err := s.Create(ctx, f.a.asOwner(), long); AssignmentProblem(err) == "" {
		t.Errorf("31 days: %v", err)
	}
	long.EndsOn = long.EndsOn.AddDate(0, 0, -1)
	if err := s.Create(ctx, f.a.asOwner(), long); err != nil {
		t.Fatal(err)
	}
	longID := f.newest(t, s).ID
	if err := s.Accept(ctx, eve.ID, longID, domain.AssignmentTermsVersion, true); err != nil {
		t.Fatal(err)
	}
	lapsed := f.assign(t, s, eve, "lapsed", false)
	if err := run(eve, "eve-before-001"); err != nil {
		t.Fatal(err)
	}
	// Time runs out: access, delivering and accepting all stop.
	ex.Now = func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }
	if err := run(eve, "eve-after-0001"); !errors.Is(err, ErrDenied) {
		t.Errorf("after expiry: %v", err)
	}
	if err := s.Deliver(ctx, eve.ID, longID, 1, "Late", 1); !errors.Is(err, ErrAssignmentClosed) {
		t.Errorf("delivering after expiry: %v", err)
	}
	if err := s.Accept(ctx, eve.ID, lapsed, domain.AssignmentTermsVersion, true); !errors.Is(err, ErrAssignmentClosed) {
		t.Errorf("accepting a lapsed invitation: %v", err)
	}
	ex.Now = nil

	// Withdrawing: if ending the work fails, nothing is withdrawn; when it
	// succeeds access stops, and registering again brings nothing back.
	wes := f.register(t, "wes@helpers.example")
	wesID := f.assign(t, s, wes, "wes", true, ToolRecordSale)
	if err := repository.WithdrawInfluencer(ctx, f.pool, wes.ID, func(context.Context, pgx.Tx) error { return errors.New("no") }); err == nil {
		t.Fatal("withdrew although ending the work failed")
	}
	if err := run(wes, "wes-before-001"); err != nil {
		t.Fatalf("a failed withdrawal ended access: %v", err)
	}
	pending := f.assign(t, s, wes, "wes-pending", false)
	if err := repository.WithdrawInfluencer(ctx, f.pool, wes.ID, func(ctx context.Context, tx pgx.Tx) error { return s.EndForWithdrawal(ctx, tx, wes.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := run(wes, "wes-after-0001"); !errors.Is(err, ErrDenied) {
		t.Errorf("after withdrawing: %v", err)
	}
	if err := s.Accept(ctx, wes.ID, pending, domain.AssignmentTermsVersion, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("a withdrawn person accepted: %v", err)
	}
	if err := repository.RegisterInfluencer(ctx, f.pool, wes.ID, domain.InfluencerInput{DisplayName: "Wes", Classification: "mentor"}); err != nil {
		t.Fatal(err)
	}
	if err := run(wes, "wes-again-0001"); !errors.Is(err, ErrDenied) {
		t.Errorf("after registering again: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM influencer_assignments WHERE id = $1 AND ended_by = 'withdrawal'`, wesID); n != 1 {
		t.Error("the withdrawal is not recorded on the assignment")
	}

	// Leaving.
	lee := f.register(t, "lee@helpers.example")
	leeID := f.assign(t, s, lee, "lee", true, ToolRecordSale)
	if err := s.Leave(ctx, lee.ID, leeID); err != nil {
		t.Fatal(err)
	}
	if err := run(lee, "lee-after-0001"); !errors.Is(err, ErrDenied) {
		t.Errorf("after leaving: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM aum_access_grants WHERE specialist_id = $1 AND revoked_by = $1`, lee.ID); n != 1 {
		t.Error("leaving did not revoke the grant in their name")
	}
}

func TestContributionRecordOnlyGrowsAndShowsTampering(t *testing.T) {
	f := newFixture(t, "aum_contributions")
	ctx := context.Background()
	s := f.assignments(f.executor(t))
	ana := f.register(t, "ana@helpers.example")
	id := f.assign(t, s, ana, "ledger", true)
	owner := f.a.asOwner()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(s.Deliver(ctx, ana.ID, id, 1, "Sales list checked", 1))
	if err := s.Deliver(ctx, ana.ID, id, 1, "Sales list checked", 1); !errors.Is(err, ErrAssignmentStale) {
		t.Errorf("the same form twice: %v", err)
	}
	if err := s.Review(ctx, owner, id, 2, true, "", 2); !errors.Is(err, ErrAssignmentStale) {
		t.Errorf("confirming what was not delivered: %v", err)
	}
	must(s.Review(ctx, owner, id, 1, false, "Two days are missing", 2))
	must(s.Deliver(ctx, ana.ID, id, 1, "Added the two days", 3))
	must(s.Review(ctx, owner, id, 1, true, "", 4))
	must(s.Deliver(ctx, ana.ID, id, 2, "Three questions sent", 5))

	a := f.newest(t, s)
	fa := a.Facts()
	if fa.Agreed != 2 || fa.Delivered != 2 || fa.Confirmed != 1 || fa.Disputed != 1 || fa.DaysToDeliver == nil || *fa.DaysToDeliver != 0 {
		t.Errorf("facts = %+v", fa)
	}
	if item := a.Items()[0]; item.State != EntryConfirmed || !item.Disputed || item.Reason != "Two days are missing" {
		t.Errorf("the dispute was lost after confirming: %+v", item)
	}

	// Satisfaction: once, only when it is over.
	if err := s.Rate(ctx, owner, id, 5, a.Seen()); !errors.Is(err, ErrAssignmentClosed) {
		t.Errorf("rated while active: %v", err)
	}
	must(s.End(ctx, owner, id))
	must(s.Rate(ctx, owner, id, 4, a.Seen()+1))
	if err := s.Rate(ctx, owner, id, 1, a.Seen()+2); !errors.Is(err, ErrAssignmentClosed) {
		t.Errorf("rated twice: %v", err)
	}
	a = f.newest(t, s)
	if a.Rating() != 4 || VerifyLedger(a) != nil {
		t.Fatalf("rating %d, %v", a.Rating(), VerifyLedger(a))
	}

	// The database refuses to change or remove an entry.
	for _, q := range []string{`UPDATE influencer_contributions SET note = 'x'`, `DELETE FROM influencer_contributions`, `DELETE FROM influencer_assignments`} {
		if _, err := f.pool.Exec(ctx, q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", q, err)
		}
	}
	// Someone who gets around that is found out: each change is made, seen
	// by the check, and undone.
	for name, q := range map[string]string{
		"a changed note":    `UPDATE influencer_contributions SET note = 'Nothing missing' WHERE kind = 'disputed'`,
		"a changed rating":  `UPDATE influencer_contributions SET rating = 5 WHERE kind = 'rated'`,
		"a removed dispute": `DELETE FROM influencer_contributions WHERE kind = 'disputed'`,
		"a removed end":     `DELETE FROM influencer_contributions WHERE kind = 'rated'`,
		"changed terms":     `UPDATE influencer_assignments SET deliverables = deliverables[1:1]`,
	} {
		tx, err := f.pool.Begin(ctx)
		must(err)
		if _, err := tx.Exec(ctx, `ALTER TABLE influencer_contributions DISABLE TRIGGER preserve_influencer_contribution`); err != nil {
			t.Fatal(err)
		}
		tag, err := tx.Exec(ctx, q)
		must(err)
		list, err := loadAssignments(ctx, tx, `WHERE a.id = $1`, id)
		must(err)
		if tag.RowsAffected() != 1 || !errors.Is(VerifyLedger(list[0]), ErrTampered) {
			t.Errorf("%s was not noticed (%d rows)", name, tag.RowsAffected())
		}
		must(tx.Rollback(ctx))
	}
	// Deleting the business takes the record with it.
	if _, err := f.pool.Exec(ctx, `UPDATE subscriptions SET status = 'canceled' WHERE workspace_id = $1`, f.a.ws); err != nil {
		t.Fatal(err)
	}
	must(repository.DeleteWorkspace(ctx, repository.New(f.pool), f.a.ws, f.a.owner.Email))
	if n := f.count(t, `SELECT count(*) FROM influencer_contributions`); n != 0 {
		t.Errorf("%d entries left after the business was deleted", n)
	}
}
