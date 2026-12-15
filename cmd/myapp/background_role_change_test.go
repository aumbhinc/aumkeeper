package main

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// refusingMailer takes every email except those to the addresses in
// refuse, which fail the way a mail server that is down does.
type refusingMailer struct {
	refuse map[string]bool
	sent   []mail.Message
}

func (m *refusingMailer) Send(_ context.Context, msg mail.Message) error {
	if m.refuse[msg.To] {
		return errors.New("smtp dial: connection refused")
	}
	m.sent = append(m.sent, msg)
	return nil
}

// Background work follows a role change (#547). The daily digest is the
// one background job that picks its recipients by role: it lists overdue
// tasks, stock and overdue invoices, which members don't get by email. A
// person demoted or removed through the team page stops getting it from
// the next run, including a digest that was waiting to be retried when
// their role changed; a person promoted starts getting it; and a second
// business's digests are unaffected.
func TestBackgroundWorkFollowsRoleChanges(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bg_roles")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	join := func(ws int, email, role string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role)
		return u
	}

	// Business A: an owner, two admins and a member. Business B: an owner
	// and an admin, the control. Both have an overdue task.
	ownerA := newAccount(t, ctx, pool, "owner-a@example.com")
	ownerA.Role = domain.RoleOwner
	wsA := ownerA.Workspace.ID
	demoted := join(wsA, "demoted@example.com", domain.RoleAdmin)
	removed := join(wsA, "removed@example.com", domain.RoleAdmin)
	promoted := join(wsA, "promoted@example.com", domain.RoleMember)
	ownerB := newAccount(t, ctx, pool, "owner-b@example.com")
	ownerB.Role = domain.RoleOwner
	wsB := ownerB.Workspace.ID
	join(wsB, "admin-b@example.com", domain.RoleAdmin)
	exec(`INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Count the till at A', CURRENT_DATE - 3)`, wsA)
	exec(`INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Count the till at B', CURRENT_DATE - 3)`, wsB)

	box := &refusingMailer{refuse: map[string]bool{}}
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, time.Local)
	sender := &digest.Sender{Store: repository.NewDigestStore(repos), Mail: box, BaseURL: "https://app.test",
		Loc: time.Local, Now: func() time.Time { return day }}
	// run sends what is due and checks exactly who got an email, and that
	// nobody was sent the other business's task.
	run := func(when string, want ...string) {
		t.Helper()
		box.sent = nil
		if _, err := sender.RunOnce(ctx); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		var got []string
		for _, m := range box.sent {
			got = append(got, m.To)
			other := "Count the till at A"
			if strings.HasSuffix(m.To, "-a@example.com") || m.To == demoted.Email || m.To == removed.Email || m.To == promoted.Email {
				other = "Count the till at B"
			}
			if strings.Contains(m.Body, other) {
				t.Errorf("%s: %s was sent the other business's task:\n%s", when, m.To, m.Body)
			}
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: digests went to %v, want %v", when, got, want)
		}
	}
	nextDay := func() { day = day.AddDate(0, 0, 1) }

	run("before any change", "owner-a@example.com", "demoted@example.com", "removed@example.com",
		"owner-b@example.com", "admin-b@example.com")

	// The owner of A demotes one admin, removes the other and promotes the
	// member, through the same service the team page uses. The owner of B
	// can't change A's people.
	onboarding := services.NewOnboardingService(accounts, &captureMailer{})
	team := services.NewTeamService(repository.NewTeamRepository(repos), onboarding, &captureMailer{})
	if err := team.SetMemberRole(ctx, ownerB, promoted.ID, domain.RoleAdmin); err == nil {
		t.Fatal("the owner of B changed a role in A")
	}
	if err := team.RemoveMember(ctx, ownerB, demoted.ID); err == nil {
		t.Fatal("the owner of B removed someone from A")
	}
	if err := team.SetMemberRole(ctx, ownerA, demoted.ID, domain.RoleMember); err != nil {
		t.Fatalf("demote: %v", err)
	}
	if err := team.RemoveMember(ctx, ownerA, removed.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := team.SetMemberRole(ctx, ownerA, promoted.ID, domain.RoleAdmin); err != nil {
		t.Fatalf("promote: %v", err)
	}

	// Later the same day nobody gets a second copy, and the new admin's
	// first digest goes out.
	run("same day, after the changes", "promoted@example.com")

	nextDay()
	run("the day after", "owner-a@example.com", "promoted@example.com", "owner-b@example.com", "admin-b@example.com")

	// A digest waiting for a retry when the role changes: mail to the new
	// admin fails, so that digest is released to be sent again. The owner
	// then makes them a member. When mail is back, the retry must not go.
	nextDay()
	box.refuse["promoted@example.com"] = true
	run("mail down for one admin", "owner-a@example.com", "owner-b@example.com", "admin-b@example.com")
	var waiting int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM digest_sends WHERE workspace_id = $1 AND user_id = $2 AND day = $3::date`,
		wsA, promoted.ID, day.Format("2006-01-02")).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if waiting != 0 {
		t.Fatalf("the failed digest should be released for a retry, found %d claims", waiting)
	}
	if err := team.SetMemberRole(ctx, ownerA, promoted.ID, domain.RoleMember); err != nil {
		t.Fatalf("demote before the retry: %v", err)
	}
	box.refuse = map[string]bool{}
	run("mail back, after the demotion")

	// The control: without the demotion the same retry does go out, so the
	// check above is not passing for another reason.
	if err := team.SetMemberRole(ctx, ownerA, promoted.ID, domain.RoleAdmin); err != nil {
		t.Fatalf("promote again: %v", err)
	}
	run("mail back, admin again", "promoted@example.com")
}
