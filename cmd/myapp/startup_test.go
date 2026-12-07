package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// With no database the site must still serve: /healthz answers (so Fly
// does not restart the app), pages render, and writes return 503.
func TestRoutesWithoutDB(t *testing.T) {
	mux := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)

	if rec := get(mux, "/healthz"); rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Errorf("/healthz: %d %q", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/", "/dashboard", "/staffs", "/timeclock", "/timesheet", "/customers", "/addcustomer"} {
		if rec := get(mux, p); rec.Code != http.StatusOK {
			t.Errorf("%s: status %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/addstaff", "/team", "/onboarding"} {
		if rec := get(mux, p); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without DB: want 503, got %d", p, rec.Code)
		}
	}
}

func TestSwapHandler(t *testing.T) {
	a, b := http.NewServeMux(), http.NewServeMux()
	a.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("a")) })
	b.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("b")) })

	s := &swapHandler{}
	s.set(a)
	if got := get(s, "/").Body.String(); got != "a" {
		t.Fatalf("got %q", got)
	}
	s.set(b)
	if got := get(s, "/").Body.String(); got != "b" {
		t.Fatalf("after swap got %q", got)
	}
}

func TestRetryUntil(t *testing.T) {
	calls := 0
	err := retryUntil(context.Background(), "test", time.Millisecond, 2*time.Millisecond, func(context.Context) error {
		calls++
		if calls < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d, want nil after 3 calls", err, calls)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = retryUntil(ctx, "test", time.Hour, time.Hour, func(context.Context) error { return errors.New("down") })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: want context.Canceled, got %v", err)
	}
}

type memStaffRepo struct{ saved []domain.Staff }

func (m *memStaffRepo) Create(_ context.Context, s domain.Staff) (domain.Staff, error) {
	s.ID = len(m.saved) + 1
	m.saved = append(m.saved, s)
	return s, nil
}
func (m *memStaffRepo) List(context.Context, int) ([]domain.Staff, error) { return m.saved, nil }

func postStaff(t *testing.T, repo *memStaffRepo, wage, dependents string) *httptest.ResponseRecorder {
	t.Helper()
	h := asAccount(
		domain.Account{Workspace: &domain.Workspace{ID: 1}},
		handlers.NewAddStaffHandler(render.NewRenderer(loadTemplates(t), false), services.NewStaffService(repo)),
	)
	form := url.Values{
		"firstName": {"Jane"}, "lastName": {"Doe"}, "role": {"Cashier"},
		"email": {"jane@example.com"}, "phoneNumber": {"(555) 123-4567"},
		"street": {"1 Main St"}, "city": {"Austin"}, "state": {"Texas"}, "zipCode": {"78701"},
		"wage": {wage}, "dependentClaims": {dependents},
	}
	req := httptest.NewRequest(http.MethodPost, "/addstaff", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A mistyped wage used to be saved as $0. It must be rejected and kept.
func TestAddStaffRejectsBadNumbers(t *testing.T) {
	for _, c := range []struct{ wage, deps, want string }{
		{"18,50", "0", "Enter an amount such as 18.50"},
		{"-5", "0", "Enter an amount such as 18.50"},
		{"18.50", "two", "Enter a whole number of 0 or more"},
		{"18.50", "-1", "Enter a whole number of 0 or more"},
	} {
		repo := &memStaffRepo{}
		rec := postStaff(t, repo, c.wage, c.deps)
		if len(repo.saved) != 0 {
			t.Errorf("wage=%q deps=%q: must not be saved", c.wage, c.deps)
		}
		body := rec.Body.String()
		if !strings.Contains(body, c.want) || !strings.Contains(body, `value="`+c.wage+`"`) {
			t.Errorf("wage=%q deps=%q: missing error %q or the typed value", c.wage, c.deps, c.want)
		}
	}
}

func TestAddStaffAcceptsGoodNumbers(t *testing.T) {
	repo := &memStaffRepo{}
	rec := postStaff(t, repo, "$18.50", "2")
	if rec.Code != http.StatusSeeOther || len(repo.saved) != 1 {
		t.Fatalf("status %d, saved %d", rec.Code, len(repo.saved))
	}
	if s := repo.saved[0]; s.Wage != 18.5 || s.DependentClaims != 2 {
		t.Fatalf("saved wrong numbers: wage=%v deps=%d", s.Wage, s.DependentClaims)
	}
}

// Every required or formatted field is checked on the server, not just in the browser.
func TestAddStaffRejectsInvalidFields(t *testing.T) {
	repo := &memStaffRepo{}
	h := http.Handler(handlers.NewAddStaffHandler(render.NewRenderer(loadTemplates(t), false), services.NewStaffService(repo)))
	form := url.Values{
		"firstName": {" "}, "lastName": {"Doe"}, "role": {"Cashier"},
		"email": {"not-an-email"}, "phoneNumber": {"555"},
		"street": {"1 Main St"}, "city": {"Austin"}, "state": {""}, "zipCode": {"7870"},
		"ssn": {"123"}, "paymentFrequency": {"daily"},
	}
	req := httptest.NewRequest(http.MethodPost, "/addstaff", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if len(repo.saved) != 0 {
		t.Fatal("invalid staff must not be saved")
	}
	for _, want := range []string{
		"First name is required", "Enter a valid email address", "Enter a valid phone number",
		"Select a state", "Enter a ZIP code like", "Enter an SSN like", "Select a valid payment frequency",
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("missing error %q", want)
		}
	}
}
