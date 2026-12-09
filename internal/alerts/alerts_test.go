package alerts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/mail"
)

type fakeMailer struct {
	mu   sync.Mutex
	sent []mail.Message
	err  error
}

func (f *fakeMailer) Send(_ context.Context, m mail.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, m)
	return nil
}

func newTestReporter(m mail.Mailer, to ...string) (*Reporter, *time.Time) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	r := New(m, to, "aumkeeper.com")
	r.now = func() time.Time { return now }
	r.send = func(f func()) { f() }
	return r, &now
}

func TestReportThrottlesRepeats(t *testing.T) {
	m := &fakeMailer{}
	r, now := newTestReporter(m, "ops@a.test", " ", "boss@a.test")

	r.Report("500 GET /orders", "500 on GET /orders", "details")
	if len(m.sent) != 2 {
		t.Fatalf("first alert: %d emails, want one per recipient", len(m.sent))
	}
	if !strings.HasPrefix(m.sent[0].Subject, "[aumkeeper.com alert] 500 on GET /orders") {
		t.Errorf("subject = %q", m.sent[0].Subject)
	}

	// Repeats within 10 minutes are counted, not sent.
	*now = now.Add(time.Minute)
	r.Report("500 GET /orders", "500 on GET /orders", "details")
	r.Report("500 GET /orders", "500 on GET /orders", "details")
	if len(m.sent) != 2 {
		t.Fatalf("repeats were emailed: %d", len(m.sent))
	}

	// A different problem is not held back by the first.
	r.Report("panic POST /addorder", "Panic on POST /addorder", "stack")
	if len(m.sent) != 4 {
		t.Fatalf("different alert: %d emails", len(m.sent))
	}

	// After the quiet period the next email says how many were skipped.
	*now = now.Add(10 * time.Minute)
	r.Report("500 GET /orders", "500 on GET /orders", "details")
	if len(m.sent) != 6 || !strings.Contains(m.sent[4].Body, "2 more time(s)") {
		t.Fatalf("after quiet period: %d emails, body %q", len(m.sent), m.sent[len(m.sent)-1].Body)
	}
}

func TestReportHourlyCap(t *testing.T) {
	m := &fakeMailer{}
	r, now := newTestReporter(m, "ops@a.test")
	r.MaxPerHour = 3
	for i := 0; i < 10; i++ {
		r.Report(string(rune('a'+i)), "problem", "d")
	}
	if len(m.sent) != 3 {
		t.Fatalf("sent %d, want hourly cap 3", len(m.sent))
	}
	*now = now.Add(time.Hour)
	r.Report("z", "problem", "d")
	if len(m.sent) != 4 {
		t.Fatalf("cap did not reset after an hour: %d", len(m.sent))
	}
}

func TestDisabledReporters(t *testing.T) {
	var nilR *Reporter
	nilR.Report("k", "s", "d") // must not panic
	for name, r := range map[string]*Reporter{
		"nil":              nilR,
		"no recipients":    New(&fakeMailer{}, nil, "x"),
		"mail not set up":  New(mail.Disabled{}, []string{"a@b.test"}, "x"),
		"no mailer at all": New(nil, []string{"a@b.test"}, "x"),
	} {
		if r.Enabled() {
			t.Errorf("%s: Enabled() = true", name)
		}
		if err := r.SendTest(context.Background()); err == nil {
			t.Errorf("%s: SendTest succeeded", name)
		}
	}
}

func TestSendTest(t *testing.T) {
	m := &fakeMailer{}
	r, _ := newTestReporter(m, "ops@a.test")
	if err := r.SendTest(context.Background()); err != nil || len(m.sent) != 1 {
		t.Fatalf("SendTest: %v, %d sent", err, len(m.sent))
	}
	m.err = errors.New("smtp down")
	if err := r.SendTest(context.Background()); err == nil {
		t.Fatal("SendTest hid a delivery error")
	}
}

func TestMiddleware(t *testing.T) {
	m := &fakeMailer{}
	r, _ := newTestReporter(m, "ops@a.test")
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("/missing", http.NotFound)
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "database unreachable", http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/orders/{id}", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "db", http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/boom/{id}", func(http.ResponseWriter, *http.Request) { panic("nil map") })
	h := Middleware(r, mux)

	get := func(path string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	if get("/ok") != 200 || get("/missing") != 404 || get("/readyz") != 503 || len(m.sent) != 0 {
		t.Fatalf("2xx, 4xx and monitor endpoints must not alert: %d sent", len(m.sent))
	}
	if code := get("/orders/12"); code != 503 || len(m.sent) != 1 {
		t.Fatalf("5xx: code %d, %d sent", code, len(m.sent))
	}
	if got := m.sent[0].Subject; !strings.Contains(got, "503 on GET /orders/{n}") {
		t.Errorf("5xx subject = %q", got)
	}
	get("/orders/13") // same route, throttled
	if len(m.sent) != 1 {
		t.Fatalf("same route alerted twice: %d", len(m.sent))
	}
	if code := get("/boom/7"); code != 500 {
		t.Fatalf("panic answered %d, want 500", code)
	}
	last := m.sent[len(m.sent)-1]
	if !strings.Contains(last.Subject, "Panic on GET /boom/{n}") || !strings.Contains(last.Body, "nil map") {
		t.Errorf("panic alert = %q / %q", last.Subject, last.Body)
	}
}

func TestMiddlewareRepanicsAbort(t *testing.T) {
	h := Middleware(nil, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want ErrAbortHandler", p)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestRecipients(t *testing.T) {
	if got := Recipients("", " B@x.test, a@x.test,b@x.test,"); strings.Join(got, ",") != "a@x.test,b@x.test" {
		t.Errorf("fallback to admins: %v", got)
	}
	if got := Recipients("ops@x.test", "a@x.test"); strings.Join(got, ",") != "ops@x.test" {
		t.Errorf("ALERT_EMAILS wins: %v", got)
	}
}

func TestRoute(t *testing.T) {
	if got := Route("/orders/12/items/3"); got != "/orders/{n}/items/{n}" {
		t.Errorf("Route = %q", got)
	}
}

func TestAlertsIncludeRequestID(t *testing.T) {
	m := &fakeMailer{}
	r, _ := newTestReporter(m, "ops@a.test")
	h := httpsec.RequestID(Middleware(r, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "db", http.StatusInternalServerError)
	})))
	req := httptest.NewRequest(http.MethodGet, "/orders/3", nil)
	req.Header.Set("Fly-Request-Id", "abc123")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if len(m.sent) != 1 || !strings.Contains(m.sent[0].Body, "Request ID: abc123 (search the logs for id=abc123)") {
		t.Fatalf("alert %+v", m.sent)
	}
}
