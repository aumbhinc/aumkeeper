package handlers

// Consented task timing (#1224): a session starts only with a participant
// code and consent, nothing is recorded without one, and only allowed
// values reach the store.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/growth"
)

func TestTaskTimingConsentAndRecord(t *testing.T) {
	var got []growth.TaskRun
	h := NewTaskTimingHandler(true, func(_ context.Context, r growth.TaskRun) error { got = append(got, r); return nil })
	post := func(fn http.HandlerFunc, form url.Values, cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: TaskTimingCookie, Value: cookie})
		}
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec
	}

	// Without consent, or with a name as the code, no session starts.
	for _, f := range []url.Values{
		{"participant": {"P1"}},
		{"participant": {"Maria"}, "consent": {"yes"}},
	} {
		rec := post(h.Start, f, "")
		if rec.Header().Get("Set-Cookie") != "" || !strings.Contains(rec.Header().Get("Location"), "problem=1") {
			t.Errorf("start %v: cookie %q location %q", f, rec.Header().Get("Set-Cookie"), rec.Header().Get("Location"))
		}
	}
	rec := post(h.Start, url.Values{"participant": {"P7"}, "consent": {"yes"}}, "")
	sc := rec.Header().Get("Set-Cookie")
	if !strings.Contains(sc, "ak_measure=P7") || !strings.Contains(sc, "SameSite=Strict") || !strings.Contains(sc, "Secure") {
		t.Fatalf("start cookie = %q", sc)
	}

	run := url.Values{"task": {"change-price"}, "method": {"dashboard"}, "attempt": {"1"}, "outcome": {"finished"},
		"duration_ms": {"42000"}, "taps": {"9"}, "errors": {"1"}}
	// No session: refused, nothing stored.
	if rec := post(h.RecordRun, run, ""); rec.Code != http.StatusForbidden || len(got) != 0 {
		t.Fatalf("without session: %d, stored %d", rec.Code, len(got))
	}
	// A forged cookie value is no session either.
	if rec := post(h.RecordRun, run, "someone@example.com"); rec.Code != http.StatusForbidden || len(got) != 0 {
		t.Fatalf("forged cookie: %d", rec.Code)
	}
	// Invalid values are refused.
	for k, v := range map[string]string{"task": "delete-store", "outcome": "maybe", "taps": "lots", "attempt": "3", "duration_ms": "99999999"} {
		bad := url.Values{}
		for kk, vv := range run {
			bad[kk] = vv
		}
		bad.Set(k, v)
		if rec := post(h.RecordRun, bad, "P7"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s=%s: %d", k, v, rec.Code)
		}
	}
	if len(got) != 0 {
		t.Fatalf("invalid runs stored: %+v", got)
	}
	// A valid run takes the participant from the session, not the form.
	run.Set("participant", "P99")
	if rec := post(h.RecordRun, run, "P7"); rec.Code != http.StatusNoContent {
		t.Fatalf("valid run: %d %s", rec.Code, rec.Body)
	}
	if len(got) != 1 || got[0].Participant != "P7" || got[0].Task != "change-price" || !got[0].Finished ||
		got[0].Duration.Seconds() != 42 || got[0].Taps != 9 || got[0].Errors != 1 {
		t.Fatalf("stored = %+v", got)
	}

	// Stop clears the cookie.
	if sc := post(h.Stop, nil, "P7").Header().Get("Set-Cookie"); !strings.Contains(sc, "ak_measure=;") || !strings.Contains(sc, "Max-Age=0") {
		t.Errorf("stop cookie = %q", sc)
	}

	// The page says what is and isn't recorded, and shows the session.
	page := func(cookie string) string {
		req := httptest.NewRequest(http.MethodGet, "/measure", nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: TaskTimingCookie, Value: cookie})
		}
		rec := httptest.NewRecorder()
		h.Page(rec, req)
		return rec.Body.String()
	}
	if b := page(""); !strings.Contains(b, "What is never recorded") || !strings.Contains(b, `name="consent"`) || !strings.Contains(b, "deleted after 180 days") {
		t.Errorf("consent page missing parts")
	}
	if b := page("P7"); !strings.Contains(b, "Measuring is on for <strong>P7</strong>") || !strings.Contains(b, "/measure/stop") {
		t.Errorf("session page missing parts")
	}
}

func TestTaskTimingTable(t *testing.T) {
	if s := taskTimingTable(nil); !strings.Contains(s, "No timed tasks yet") {
		t.Errorf("empty table: %s", s)
	}
	s := taskTimingTable([]growth.TaskRow{{Task: "change-price", Label: "Change a price", Method: "dashboard",
		Runs: 5, Finished: 4, Abandoned: 1, Participants: 3, Errors: 5, MedianSeconds: 42.5, MedianTaps: 11, Learning: 0.625}})
	for _, want := range []string{"Change a price", "4 (80%)", "42.5 s", "<td>11</td>", "0.62"} {
		if !strings.Contains(s, want) {
			t.Errorf("table lacks %q: %s", want, s)
		}
	}
}

// Switched off (the default, and production), every route is a 404 and
// nothing is recorded, even with a session cookie (review of #1284).
func TestTaskTimingOffByDefault(t *testing.T) {
	stored := 0
	h := NewTaskTimingHandler(false, func(context.Context, growth.TaskRun) error { stored++; return nil })
	form := url.Values{"participant": {"P1"}, "consent": {"yes"}, "task": {"change-price"}, "method": {"dashboard"},
		"attempt": {"1"}, "outcome": {"finished"}, "duration_ms": {"1000"}, "taps": {"1"}, "errors": {"0"}}
	for name, fn := range map[string]http.HandlerFunc{"page": h.Page, "start": h.Start, "stop": h.Stop, "record": h.RecordRun} {
		req := httptest.NewRequest(http.MethodPost, "/measure", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: TaskTimingCookie, Value: "P1"})
		rec := httptest.NewRecorder()
		fn(rec, req)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s while off: %d, cookie %q", name, rec.Code, rec.Header().Get("Set-Cookie"))
		}
	}
	if stored != 0 {
		t.Errorf("recorded %d runs while off", stored)
	}
	rec := httptest.NewRecorder()
	ClearTaskTimingCookie(rec)
	if sc := rec.Header().Get("Set-Cookie"); !strings.Contains(sc, "ak_measure=;") || !strings.Contains(sc, "Max-Age=0") {
		t.Errorf("sign-out clear = %q", sc)
	}
}
