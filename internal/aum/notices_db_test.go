package aum

// Session notices on Postgres (#954): one notice per transition, only for
// the person who asked and only in their business, none after a cancel, and
// one email per notice however often the mailer runs. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"aumkeeper/internal/mail"
)

type noticeMail struct {
	mu   sync.Mutex
	sent []mail.Message
}

func (m *noticeMail) Send(_ context.Context, msg mail.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *noticeMail) take() []mail.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.sent
	m.sent = nil
	return out
}

func (f *fixture) notices(t *testing.T, where string, args ...any) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM aum_session_notices WHERE `+where, args...)
}

func TestSessionNoticeOncePerTransitionAndOneEmail(t *testing.T) {
	f := newFixture(t, "aum_notice_flow")
	ctx := context.Background()
	look := &sideEffect{}
	eng := f.engine(t, nil, look.tool("look", TierRead, true))
	member, owner := f.a.asMember(), f.a.asOwner()
	box := &noticeMail{}
	mailer := &NoticeMailer{Store: NewPGNotices(f.pool), Mail: box, BaseURL: "https://aumkeeper.test"}

	obj, _, _, err := eng.Submit(ctx, member, "notice-flow-001", Plan{Title: "Check stock", Steps: []Step{
		{Ref: "ok", Approval: true}, {Ref: "look", Tool: "look", After: []string{"ok"}}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	// It waits for approval: one notice, to the person who asked.
	if n := f.notices(t, `objective_id = $1 AND kind = 'needs_approval' AND user_id = $2`, obj.ID, f.a.member.ID); n != 1 {
		t.Fatalf("needs_approval notices for the requester = %d, want 1", n)
	}
	// Driving it again, as the background worker would, adds nothing.
	for range 3 {
		if err := eng.Drive(ctx, f.a.ws, obj.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.notices(t, `objective_id = $1`, obj.ID); n != 1 {
		t.Fatalf("notices after repeated drives = %d, want 1", n)
	}
	np := NewPGNotices(f.pool)
	if got, _ := np.Unseen(ctx, f.a.ws, f.a.member.ID); !got[obj.ID] || len(got) != 1 {
		t.Errorf("requester's unseen = %v", got)
	}
	// Nobody else in the business, and nobody in another business, has one.
	for name, who := range map[string][2]int{"owner": {f.a.ws, f.a.owner.ID}, "other business owner": {f.b.ws, f.b.owner.ID},
		"requester in other business": {f.b.ws, f.a.member.ID}} {
		if got, err := np.Unseen(ctx, who[0], who[1]); err != nil || len(got) != 0 {
			t.Errorf("%s sees %v, %v", name, got, err)
		}
	}

	// One email, once, however often the mailer runs.
	for range 3 {
		if _, err := mailer.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sent := box.take()
	if len(sent) != 1 || sent[0].To != f.a.member.Email || !strings.Contains(sent[0].Subject, "needs your approval") ||
		!strings.Contains(sent[0].Body, "/aum/sessions?open=") {
		t.Fatalf("emails after the approval wait: %+v", sent)
	}

	// Approving finishes it: one more notice, one more email. The approval
	// notice is resolved, so only the finish is new.
	if _, err := eng.Decide(ctx, owner, obj.ID, "ok", true); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if o, _ := f.status(t, eng, member, obj.ID); o.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s", o.Status)
	}
	if n := f.notices(t, `objective_id = $1`, obj.ID); n != 2 || f.notices(t, `objective_id = $1 AND kind = 'succeeded'`, obj.ID) != 1 {
		t.Fatalf("notices after finishing = %d, want the approval and one 'succeeded'", n)
	}
	for range 3 {
		if _, err := mailer.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if sent := box.take(); len(sent) != 1 || !strings.Contains(sent[0].Subject, "finished") {
		t.Fatalf("emails after finishing: %+v", sent)
	}
	if _, _, err := eng.Cancel(ctx, member, obj.ID); err != nil {
		t.Fatal(err)
	}
	if n := f.notices(t, `objective_id = $1`, obj.ID); n != 2 {
		t.Errorf("a cancel after the end changed the notices: %d", n)
	}

	// Opening a session clears its badge.
	if got, _ := np.Unseen(ctx, f.a.ws, f.a.member.ID); !got[obj.ID] {
		t.Fatalf("the finish should be unseen: %v", got)
	}
	if err := np.Seen(ctx, f.a.ws, f.a.owner.ID, obj.ID); err != nil { // someone else opening it changes nothing
		t.Fatal(err)
	}
	if got, _ := np.Unseen(ctx, f.a.ws, f.a.member.ID); !got[obj.ID] {
		t.Errorf("another person opening the session cleared the requester's badge")
	}
	if err := np.Seen(ctx, f.a.ws, f.a.member.ID, obj.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := np.Unseen(ctx, f.a.ws, f.a.member.ID); len(got) != 0 {
		t.Errorf("unseen after opening = %v", got)
	}
}

func TestSessionNoticeForFailure(t *testing.T) {
	f := newFixture(t, "aum_notice_fail")
	ctx := context.Background()
	broken := Tool{
		Name: "broken", Tier: TierRead, Rerunnable: true,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			return nil, &Failure{Message: "Nope."}
		},
	}
	eng := f.engine(t, nil, broken)
	member := f.a.asMember()
	obj, _, _, err := eng.Submit(ctx, member, "notice-fail-0001", Plan{Title: "Doomed", Steps: []Step{{Ref: "a", Tool: "broken"}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if o, _ := f.status(t, eng, member, obj.ID); o.Status != ObjectiveFailed {
		t.Fatalf("objective %s", o.Status)
	}
	if n := f.notices(t, `objective_id = $1 AND kind = 'failed' AND user_id = $2`, obj.ID, f.a.member.ID); n != 1 {
		t.Errorf("failed notices = %d, want 1", n)
	}
	box := &noticeMail{}
	mailer := &NoticeMailer{Store: NewPGNotices(f.pool), Mail: box}
	for range 2 {
		if _, err := mailer.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if sent := box.take(); len(sent) != 1 || !strings.Contains(sent[0].Subject, "could not finish") {
		t.Errorf("emails: %+v", sent)
	}
}

// Stopping a session that waits for approval sends nothing, now or later,
// and leaves nothing on the badge.
func TestSessionNoticeNoneAfterCancel(t *testing.T) {
	f := newFixture(t, "aum_notice_cancel")
	ctx := context.Background()
	look := &sideEffect{}
	eng := f.engine(t, nil, look.tool("look", TierRead, true))
	member := f.a.asMember()
	obj, _, _, err := eng.Submit(ctx, member, "notice-cancel-01", Plan{Title: "Wait then stop", Steps: []Step{
		{Ref: "ok", Approval: true}, {Ref: "look", Tool: "look", After: []string{"ok"}}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if n := f.notices(t, `objective_id = $1`, obj.ID); n != 1 {
		t.Fatalf("notices before cancel = %d", n)
	}
	// Cancelled before the mailer ran: the email never goes out.
	if _, _, err := eng.Cancel(ctx, member, obj.ID); err != nil {
		t.Fatal(err)
	}
	// Late drives and a late settle add nothing.
	if err := eng.Drive(ctx, f.a.ws, obj.ID); err != nil {
		t.Fatal(err)
	}
	if n := f.notices(t, `objective_id = $1`, obj.ID); n != 1 {
		t.Errorf("notices after cancel = %d, want only the earlier approval notice", n)
	}
	np := NewPGNotices(f.pool)
	if got, _ := np.Unseen(ctx, f.a.ws, f.a.member.ID); len(got) != 0 {
		t.Errorf("badge after cancel = %v", got)
	}
	box := &noticeMail{}
	mailer := &NoticeMailer{Store: np, Mail: box}
	if _, err := mailer.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if sent := box.take(); len(sent) != 0 {
		t.Errorf("emails after cancel: %+v", sent)
	}
}

// A person who left the business, or a notice that went stale, gets no email.
func TestSessionNoticeEmailSkipsFormerMembersAndStaleNotices(t *testing.T) {
	f := newFixture(t, "aum_notice_skip")
	ctx := context.Background()
	look := &sideEffect{}
	eng := f.engine(t, nil, look.tool("look", TierRead, true))
	member := f.a.asMember()
	box := &noticeMail{}
	mailer := &NoticeMailer{Store: NewPGNotices(f.pool), Mail: box}

	left, _, _, err := eng.Submit(ctx, member, "notice-skip-0001", Plan{Title: "Left", Steps: []Step{{Ref: "a", Tool: "look"}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mailer.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if sent := box.take(); len(sent) != 0 {
		t.Errorf("a former member was emailed: %+v", sent)
	}
	if n := f.notices(t, `objective_id = $1 AND emailed_at IS NULL`, left.ID); n != 1 {
		t.Errorf("the skipped notice should stay unsent, got %d", n)
	}

	owner := f.a.asOwner()
	old, _, _, err := eng.Submit(ctx, owner, "notice-skip-0002", Plan{Title: "Old", Steps: []Step{{Ref: "a", Tool: "look"}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if _, err := f.pool.Exec(ctx, `UPDATE aum_session_notices SET created_at = NOW() - interval '3 days' WHERE objective_id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mailer.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if sent := box.take(); len(sent) != 0 {
		t.Errorf("a stale notice was emailed: %+v", sent)
	}
}

func TestNoticeComposeKeepsTheSubjectOnOneLine(t *testing.T) {
	m := &NoticeMailer{BaseURL: "https://aumkeeper.test/"}
	msg := m.Compose(DueNotice{ID: 1, ObjectiveID: 7, Kind: NoticeNeedsApproval, Email: "a@example.com", Title: "Plan\r\nBcc: x@example.com"})
	if strings.ContainsAny(msg.Subject, "\r\n") || strings.Contains(msg.Body, "\r") {
		t.Errorf("control characters survived: %q / %q", msg.Subject, msg.Body)
	}
	if !strings.Contains(msg.Body, "https://aumkeeper.test/aum/sessions?open=7") {
		t.Errorf("body has no link: %q", msg.Body)
	}
}
