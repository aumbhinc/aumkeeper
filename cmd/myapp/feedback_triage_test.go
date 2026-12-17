package main

// #941 (D06-06): every piece of in-app feedback reaches the weekly triage
// list at /admin/feedback with its business and page, even when the email
// copy to the team inbox fails.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type failingMailer struct {
	mu    sync.Mutex
	tries int
}

func (m *failingMailer) Send(context.Context, mailer.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tries++
	return errors.New("smtp: connection refused")
}

func TestFeedbackReachesTriageWhenEmailFails(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_feedback_triage")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mail := &failingMailer{}
	svc := services.NewFeedbackService(repository.NewFeedbackRepository(repository.New(pool)), mail, "team@aumkeeper.test",
		[]string{"team@aumkeeper.test"}, "https://app.test")
	h := handlers.NewFeedbackHandler(render.NewRenderer(loadTemplates(t), false), svc)
	owner := newAccount(t, ctx, pool, "owner@gmart.test")
	team := newAccount(t, ctx, pool, "team@aumkeeper.test")

	form := url.Values{"kind": {"problem"}, "message": {"Checkout button hidden on my phone"}, "page": {"/online-store"}}
	req := httptest.NewRequest(http.MethodPost, "/feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	asAccount(owner, h).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("submit with a failing mailer: %d %s", rec.Code, rec.Body.String())
	}
	if mail.tries != 1 {
		t.Errorf("email copy attempted %d times, want 1", mail.tries)
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/feedback?status=new", nil)
	rec = httptest.NewRecorder()
	asAccount(team, h).ServeHTTP(rec, req)
	inbox := rec.Body.String()
	for _, want := range []string{"Checkout button hidden on my phone", owner.Workspace.Name, "/online-store", "owner@gmart.test"} {
		if !strings.Contains(inbox, want) {
			t.Errorf("triage list is missing %q", want)
		}
	}
}
