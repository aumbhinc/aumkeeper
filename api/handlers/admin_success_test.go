package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/aumai"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/success"
)

func TestSuccessRequiresAdmin(t *testing.T) {
	h := &AdminHandler{Success: func(context.Context) ([]success.Customer, bool, error) {
		t.Fatal("unauthorized request loaded customer success")
		return nil, false, nil
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d", w.Code)
	}
}

func TestSuccessPage(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	stuck := success.Classify(success.Signals{WorkspaceID: 1, Name: "Glass <Shop>", CreatedAt: now.Add(-10 * 24 * time.Hour),
		FirstProductAt: ago(5 * 24 * time.Hour)}, now)
	waiting := success.Classify(success.Signals{WorkspaceID: 2, Name: "Corner", CreatedAt: now.Add(-time.Hour),
		StoreEnabled: true, PublishedCount: 1, OrderableCount: 1, FirstOnlineAt: ago(30 * time.Hour), OrdersWaiting: 1}, now)
	moving := success.Classify(success.Signals{WorkspaceID: 3, Name: "New Cafe", CreatedAt: now.Add(-10 * time.Minute)}, now)
	list := []success.Customer{moving, stuck, waiting}
	success.Sort(list)

	h := &AdminHandler{Success: func(context.Context) ([]success.Customer, bool, error) { return list, false, nil }}
	w := httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	body := w.Body.String()
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(body, `name="viewport"`) {
		t.Fatalf("unexpected response %d", w.Code)
	}
	for _, want := range []string{
		"<strong>2 need a person</strong>",
		"Glass &lt;Shop&gt;",
		"No progress for 5 days",
		"In the way: 1 online order waiting over 24 hours",
		"Next: Add the first product with a price",
		"No stalled businesses.",
		"<li>Registered <strong>1</strong></li>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Count(body, `href="mailto:`) != 0 {
		t.Error("no owner email, so no draft link")
	}
	if strings.Contains(body, "Glass <Shop>") {
		t.Error("business name not escaped")
	}
	person, movingAt := strings.Index(body, "<h2>Needs a person</h2>"), strings.Index(body, "<h2>Moving</h2>")
	if i := strings.Index(body, "New Cafe"); person < 0 || movingAt < person || i < movingAt {
		t.Error("a moving business must be listed after the ones needing a person")
	}

	h.Success = func(context.Context) ([]success.Customer, bool, error) { return nil, false, errors.New("down") }
	w = httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("load error: got %d", w.Code)
	}
	h.Success = nil
	w = httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired: got %d", w.Code)
	}
}

func TestSuccessCardDraftsAnEmailOnlyWhenStuck(t *testing.T) {
	now := time.Now()
	stuck := success.Classify(success.Signals{WorkspaceID: 1, Name: "Glass", OwnerEmail: "owner@example.test",
		CreatedAt: now.Add(-10 * 24 * time.Hour)}, now)
	card := successCard(stuck, now, time.UTC)
	if !strings.Contains(card, `href="mailto:owner@example.test?subject=Your%20AumKeeper%20store`) || !strings.Contains(card, "no%20products%20yet") {
		t.Fatalf("stuck card: %s", card)
	}
	fresh := success.Classify(success.Signals{WorkspaceID: 2, Name: "New", OwnerEmail: "new@example.test", CreatedAt: now}, now)
	if strings.Contains(successCard(fresh, now, time.UTC), "mailto:") {
		t.Fatal("a business that is moving gets no draft")
	}
}

func TestSuccessActionRequiredInbox(t *testing.T) {
	now := time.Now()
	last := now.Add(-time.Minute)
	cp := now.Add(-30 * time.Second)
	resolved := now.Add(-time.Hour)
	in := aumai.Inbox{
		Action: []aumai.Incident{
			{ID: 7, WorkspaceID: 2, Business: "Corner <Store>", Code: aumai.OrdersWaiting, Severity: aumai.Critical,
				Owner: aumai.Customer, Status: "open", DetectedAt: now.Add(-5 * time.Minute), Checkpoints: 3, LastCheckpoint: &cp},
			{ID: 8, WorkspaceID: 3, Code: aumai.NoProgress, Severity: aumai.High, Owner: aumai.Founder,
				Status: "acknowledged", DetectedAt: now.Add(-time.Hour)},
		},
		Others: []aumai.Incident{
			{ID: 9, WorkspaceID: 1, Business: "Glass Shop", Code: aumai.NobodyCanOrder, Severity: aumai.High,
				Owner: aumai.Engineering, Status: "open", DetectedAt: now.Add(-time.Hour),
				Evidence: map[string]int{"published": 1, "orderable": 0}},
		},
		Resolved: []aumai.Incident{
			{ID: 6, WorkspaceID: 4, Code: aumai.StoreEmpty, Status: "resolved", ResolvedAt: &resolved, Resolution: "verified_cleared"},
		},
		Metrics: aumai.Metrics{Open: 3, Critical: 1, Resolved7d: 1, MeanResolve: 20 * time.Minute, LastRun: &last},
	}
	h := &AdminHandler{
		Success:   func(context.Context) ([]success.Customer, bool, error) { return nil, false, nil },
		Incidents: func(context.Context) (aumai.Inbox, error) { return in, nil },
	}
	w := httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	body := w.Body.String()
	for _, want := range []string{
		"<h2>Action required</h2>",
		"<strong>3 open</strong>, 1 critical",
		"Corner &lt;Store&gt;",
		"3 checkpoints",
		"Minimum action: The owner accepts and fulfills",
		`action="/admin/success/incidents/7/acknowledge"`,
		`action="/admin/success/incidents/8/close"`,
		"Business 3",
		"Sanitized issue draft",
		"verified cleared from the business",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("inbox missing %q", want)
		}
	}
	if strings.Contains(body, "/admin/success/incidents/8/acknowledge") {
		t.Error("an acknowledged incident offers acknowledge again")
	}
	if strings.Contains(body, "/admin/success/incidents/9/") {
		t.Error("engineering incidents are not founder decisions")
	}
	if strings.Index(body, "Action required") > strings.Index(body, "<h2>Needs a person</h2>") {
		t.Error("the inbox comes before the business list")
	}

	h.Incidents = func(context.Context) (aumai.Inbox, error) { return aumai.Inbox{}, errors.New("down") }
	w = httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "can't be loaded right now") {
		t.Errorf("an inbox failure must not hide the businesses: %d", w.Code)
	}
}

func TestIncidentAct(t *testing.T) {
	var got []string
	h := &AdminHandler{IncidentAct: func(_ context.Context, id int64, action string, user int64) error {
		got = append(got, action)
		if id == 404 {
			return aumai.ErrNoChange
		}
		if id == 500 {
			return errors.New("db down")
		}
		return nil
	}}
	do := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.incidentAct(w, httptest.NewRequest(method, path, nil), domain.Account{User: domain.User{ID: 1}})
		return w
	}
	if w := do(http.MethodPost, "/admin/success/incidents/7/acknowledge"); w.Code != http.StatusSeeOther ||
		w.Header().Get("Location") != "/admin/success#incident-7" {
		t.Errorf("acknowledge: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := do(http.MethodPost, "/admin/success/incidents/404/close"); w.Code != http.StatusSeeOther {
		t.Errorf("no change: %d", w.Code)
	}
	if w := do(http.MethodPost, "/admin/success/incidents/500/close"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("error: %d", w.Code)
	}
	for _, path := range []string{"/admin/success/incidents/7/approve", "/admin/success/incidents/x/close",
		"/admin/success/incidents/7", "/admin/success/incidents/-1/close"} {
		if w := do(http.MethodPost, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := do(http.MethodGet, "/admin/success/incidents/7/close"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
	if strings.Join(got, ",") != "acknowledge,close,close" {
		t.Errorf("actions = %v", got)
	}
	// Non-admins never reach it.
	h2 := &AdminHandler{IncidentAct: func(context.Context, int64, string, int64) error {
		t.Fatal("unauthorized incident action")
		return nil
	}}
	w := httptest.NewRecorder()
	h2.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/success/incidents/7/close", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("unauthorized: %d", w.Code)
	}
}

func TestSuccessShowsActivationTimes(t *testing.T) {
	now := time.Now()
	created := now.Add(-3 * time.Hour)
	at := func(d time.Duration) *time.Time { x := created.Add(d); return &x }
	list := []success.Customer{
		success.Classify(success.Signals{WorkspaceID: 1, Name: "Quick", CreatedAt: created, FirstProductAt: at(time.Minute),
			WentOnlineAt: at(2 * time.Minute), FirstPaidSaleAt: at(4 * time.Minute), StoreEnabled: true, PublishedCount: 1}, now),
		success.Classify(success.Signals{WorkspaceID: 2, Name: "Unrecorded", CreatedAt: created,
			FirstPublishedAt: at(time.Minute), StoreEnabled: true, PublishedCount: 1, PaidSaleUntimed: true}, now),
		success.Classify(success.Signals{WorkspaceID: 3, Name: "Prepared", CreatedAt: created, Unclaimed: true}, now),
		success.Classify(success.Signals{WorkspaceID: 4, Name: "Claimed", CreatedAt: created, StaffPrepared: true}, now),
	}
	weeks := []success.Week{{Start: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), Registered: 3, WithinTarget: 1,
		Product:  success.Step{Reached: 2, Timed: 2, Median: 130 * time.Minute},
		PaidSale: success.Step{Reached: 1}}}
	h := &AdminHandler{
		Success:      func(context.Context) ([]success.Customer, bool, error) { return list, false, nil },
		SuccessWeeks: func(context.Context) ([]success.Week, error) { return weeks, nil },
	}
	page := func() string {
		w := httptest.NewRecorder()
		h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("got %d", w.Code)
		}
		return w.Body.String()
	}
	body := page()
	for _, want := range []string{
		"first product 1 min · went online 2 min · first paid sale 4 min",
		"first product not yet · went online not recorded (online now) · first paid sale not recorded",
		"Prepared by our team and not registered yet",
		"Prepared by our team before the owner registered",
		"starting Monday (UTC)",
		"<th>Sale within 5 min</th>",
		"<td>Dec 21</td><td>3</td><td>2<br>median 2 h 10 min (of 2)</td><td>0</td><td>1<br>time not recorded</td><td>1</td>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// A product's creation time is never shown as the time it went online.
	if strings.Contains(body, "Store live since "+adminWhen(*at(time.Minute), now, time.UTC)) {
		t.Error("creation time shown as going online")
	}

	h.SuccessWeeks = func(context.Context) ([]success.Week, error) { return nil, errors.New("down") }
	if !strings.Contains(page(), "The weekly numbers can't be loaded right now.") {
		t.Error("a weekly error must leave the page working")
	}
}
