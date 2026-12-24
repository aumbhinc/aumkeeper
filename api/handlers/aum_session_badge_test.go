package handlers

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
)

// fakeNotices plays the notice store for the sessions page (#954).
type fakeNotices struct {
	unseen    map[int64]bool
	gotWS     int
	gotUser   int
	seenCalls []int64
}

func (f *fakeNotices) Unseen(_ context.Context, ws, user int) (map[int64]bool, error) {
	f.gotWS, f.gotUser = ws, user
	return f.unseen, nil
}

func (f *fakeNotices) Seen(_ context.Context, _, _ int, id int64) error {
	f.seenCalls = append(f.seenCalls, id)
	return nil
}

// The sidebar badge counts sessions with news, marks each one in the list,
// and opening a session clears its mark. The notices are asked for with the
// signed-in person and business only.
func TestAumSessionsBadgeShowsNewSessionsAndClearsOnOpen(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	obj := func(id int64, title, status string) aum.Objective {
		return aum.Objective{ID: id, Title: title, Status: status, CreatedAt: at}
	}
	f := &fakeSessions{
		rows: []aum.Session{
			{Objective: obj(2, "Review stock", aum.ObjectiveSucceeded), StepsDone: 1, StepsTotal: 1},
			{Objective: obj(1, "Build a site", aum.ObjectiveRunning), Blocked: true, StepsDone: 0, StepsTotal: 2},
		},
		objs: map[int64]aum.Objective{2: obj(2, "Review stock", aum.ObjectiveSucceeded)},
		open: map[int64][]aum.Task{2: {{Ref: "a", Tool: "look", Status: aum.TaskSucceeded, Attempts: 1}}},
	}
	notices := &fakeNotices{unseen: map[int64]bool{1: true, 2: true}}
	h := sessionsPage(t, f)
	h.Notices = notices
	member := domain.Account{User: domain.User{ID: 5}, Role: domain.RoleMember, Workspace: &domain.Workspace{ID: 7}}

	code, body := getSessions(t, h, member, "/aum/sessions")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if notices.gotWS != 7 || notices.gotUser != 5 {
		t.Errorf("notices asked for business %d, person %d", notices.gotWS, notices.gotUser)
	}
	if !strings.Contains(body, "2 new") || strings.Count(body, ">New<") != 2 {
		t.Errorf("badge or row marks missing:\n%s", body)
	}
	if len(notices.seenCalls) != 0 {
		t.Errorf("listing marked sessions seen: %v", notices.seenCalls)
	}

	code, body = getSessions(t, h, member, "/aum/sessions?open=2")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if len(notices.seenCalls) != 1 || notices.seenCalls[0] != 2 {
		t.Errorf("opening session 2 marked %v seen", notices.seenCalls)
	}
	if !strings.Contains(body, "1 new") || strings.Count(body, ">New<") != 1 {
		t.Errorf("after opening, one session should still be new:\n%s", body)
	}

	// A missing notice store shows no badge and still renders.
	h.Notices = nil
	if code, body = getSessions(t, h, member, "/aum/sessions"); code != http.StatusOK || strings.Contains(body, "ses-tag\">") {
		t.Errorf("without notices: status %d, badge shown: %v", code, strings.Contains(body, "ses-tag\">"))
	}
}
