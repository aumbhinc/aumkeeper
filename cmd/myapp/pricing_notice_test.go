package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// noticeMail records what is sent, or refuses when fail is set.
type noticeMail struct {
	sent []mail.Message
	fail bool
}

func (m *noticeMail) Send(_ context.Context, msg mail.Message) error {
	if m.fail {
		return errors.New("mail server down")
	}
	m.sent = append(m.sent, msg)
	return nil
}

// The pricing notice (#145): only platform admins reach it, it emails the
// creators of the businesses an admin selects, at most once each, never an
// unclaimed business, and only after SEND is typed. The test action goes to
// the admin alone and records nothing.
func TestPricingNotice(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pricing_notice")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{
		BaseURL: "https://app.test", AdminEmails: []string{"staff@aumkeeper.test"}, SalesEmail: "sales@aumkeeper.test",
	})
	r := render.NewRenderer(loadTemplates(t), false)

	alpha := newAccount(t, ctx, pool, "alpha@example.com")
	alpha.Role = domain.RoleOwner
	bravo := newAccount(t, ctx, pool, "bravo@example.com")
	bravo.Role = domain.RoleOwner
	charlie := newAccount(t, ctx, pool, "charlie@example.com")
	charlie.Role = domain.RoleOwner
	staff := newAccount(t, ctx, pool, "staff@aumkeeper.test")
	staff.Role = domain.RoleOwner
	for acct, name := range map[*domain.Account]string{&alpha: "Alpha Bakery", &bravo: "Bravo Hardware", &charlie: "Charlie Prospect"} {
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET name = $1 WHERE id = $2`, name, acct.Workspace.ID); err != nil {
			t.Fatal(err)
		}
	}

	sent := &noticeMail{}
	h := handlers.NewPricingNoticeHandler(r, repository.NewPricingNoticeStore(repos), svc, sent)
	h.Now = func() time.Time { return time.Date(2026, 12, 18, 23, 30, 0, 0, time.UTC) }
	const startsLabel = "Friday, January 1, 2027"
	mux := http.NewServeMux()
	mux.Handle("GET /admin/pricing-notice", h)
	mux.Handle("POST /admin/pricing-notice/send", h)
	mux.Handle("POST /admin/pricing-notice/test", h)
	mux.Handle("POST /admin/pricing-notice/sales-test", h)

	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	notices := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pricing_notices`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	id := func(a domain.Account) string { return strconv.Itoa(a.Workspace.ID) }
	sendForm := func(confirm string, accts ...domain.Account) url.Values {
		f := url.Values{"confirm": {confirm}}
		for _, a := range accts {
			f.Add("ws", id(a))
		}
		return f
	}
	const base = "/admin/pricing-notice"

	// An owner who is not a platform admin gets nothing: not the page, not
	// any of the three actions.
	if rec := do(alpha, http.MethodGet, base, nil); rec.Code != http.StatusNotFound {
		t.Errorf("owner opening the page: %d, want 404", rec.Code)
	}
	for _, path := range []string{"/send", "/test", "/sales-test"} {
		form := sendForm("SEND", alpha, bravo)
		if rec := do(alpha, http.MethodPost, base+path, form); rec.Code != http.StatusNotFound {
			t.Errorf("owner posting to %s: %d, want 404", path, rec.Code)
		}
	}
	if len(sent.sent) != 0 || notices() != 0 {
		t.Fatalf("an owner sent %d emails and recorded %d notices", len(sent.sent), notices())
	}

	// A prospect-style business: unclaimed, so it can never be chosen.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET unclaimed = true WHERE id = $1`, charlie.Workspace.ID); err != nil {
		t.Fatal(err)
	}

	// The page for staff: status, readiness as yes or no, businesses.
	page := do(staff, http.MethodGet, base, nil)
	if page.Code != http.StatusOK {
		t.Fatalf("staff opening the page: %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"No notice has been sent yet", "Sales address configured: yes", "Platform admin addresses configured: 1",
		"Outgoing mail configured: yes", "Card checkout off: yes", "Alpha Bakery", "alpha@example.com", "Bravo Hardware", "unclaimed"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "sales@aumkeeper.test") {
		t.Error("the page shows the sales address; readiness is yes or no only")
	}
	if !strings.Contains(body, `id="pn-ws-`+id(alpha)+`"`) || strings.Contains(body, `id="pn-ws-`+id(charlie)+`"`) {
		t.Error("an eligible business needs a checkbox and an unclaimed one must not have one")
	}

	// Without SEND, nothing goes out.
	for _, confirm := range []string{"", "send", "yes"} {
		rec := do(staff, http.MethodPost, base+"/send", sendForm(confirm, alpha))
		if loc := rec.Header().Get("Location"); loc != base+"?err=confirm" {
			t.Errorf("confirm %q: %q", confirm, loc)
		}
	}
	if len(sent.sent) != 0 || notices() != 0 {
		t.Fatalf("sent %d emails and recorded %d notices without SEND", len(sent.sent), notices())
	}

	// Outgoing mail not configured: the whole action is refused.
	off := *h
	off.Mail = mail.Disabled{}
	offMux := http.NewServeMux()
	offMux.Handle("POST /admin/pricing-notice/send", &off)
	req := httptest.NewRequest(http.MethodPost, base+"/send", strings.NewReader(sendForm("SEND", alpha).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	asAccount(staff, offMux).ServeHTTP(rec, req)
	if loc := rec.Header().Get("Location"); loc != base+"?err=mail" || notices() != 0 {
		t.Errorf("mail off: %q, %d notices", loc, notices())
	}

	// A failed send is counted and its claim released.
	sent.fail = true
	rec = do(staff, http.MethodPost, base+"/send", sendForm("SEND", alpha))
	if loc := rec.Header().Get("Location"); loc != base+"?already=0&failed=1&sent=0&skipped=0" || notices() != 0 {
		t.Errorf("failed send: %q, %d notices (the claim must be released)", loc, notices())
	}
	sent.fail = false

	// Send to one selected business: one message to its creator, dated 14
	// days after the day it was sent.
	rec = do(staff, http.MethodPost, base+"/send", sendForm("SEND", alpha))
	if loc := rec.Header().Get("Location"); loc != base+"?already=0&failed=0&sent=1&skipped=0" {
		t.Fatalf("send: %q", loc)
	}
	if len(sent.sent) != 1 {
		t.Fatalf("sent %d emails, want 1", len(sent.sent))
	}
	if m := sent.sent[0]; m.To != "alpha@example.com" || m.Subject != "AumKeeper pricing starts on "+startsLabel ||
		!strings.Contains(m.Body, "Alpha Bakery") || !strings.Contains(m.Body, "Pricing starts on "+startsLabel) {
		t.Errorf("notice: to %q subject %q", m.To, m.Subject)
	}
	body = do(staff, http.MethodGet, base, nil).Body.String()
	for _, want := range []string{"Notice sent Dec 18, 2026; pricing starts Jan 1, 2027", "Early access may end on or after " + startsLabel} {
		if !strings.Contains(body, want) {
			t.Errorf("page after send missing %q", want)
		}
	}
	if strings.Contains(body, "No notice has been sent yet") || strings.Contains(body, `id="pn-ws-`+id(alpha)+`"`) {
		t.Error("a notified business must show as sent, with no checkbox")
	}

	// A second send for the same business sends nothing.
	rec = do(staff, http.MethodPost, base+"/send", sendForm("SEND", alpha))
	if loc := rec.Header().Get("Location"); loc != base+"?already=1&failed=0&sent=0&skipped=0" || len(sent.sent) != 1 {
		t.Errorf("second send: %q, %d emails", loc, len(sent.sent))
	}

	// An unclaimed business is never sent to, even when its id is posted.
	rec = do(staff, http.MethodPost, base+"/send", sendForm("SEND", charlie))
	if loc := rec.Header().Get("Location"); loc != base+"?already=0&failed=0&sent=0&skipped=1" {
		t.Errorf("unclaimed: %q", loc)
	}
	// A business that was not selected got nothing.
	if len(sent.sent) != 1 || notices() != 1 {
		t.Fatalf("%d emails and %d notices, want 1 and 1 (only Alpha was chosen)", len(sent.sent), notices())
	}

	// The test action goes to the signed-in admin only and records nothing.
	rec = do(staff, http.MethodPost, base+"/test", url.Values{"ws": {id(bravo)}})
	if loc := rec.Header().Get("Location"); loc != base+"?test=ok" {
		t.Fatalf("test: %q", loc)
	}
	if len(sent.sent) != 2 {
		t.Fatalf("%d emails after the test, want 2", len(sent.sent))
	}
	if m := sent.sent[1]; m.To != "staff@aumkeeper.test" || m.Subject != "[Test] AumKeeper pricing starts on "+startsLabel || !strings.Contains(m.Body, "Bravo Hardware") {
		t.Errorf("test email: to %q subject %q", m.To, m.Subject)
	}
	if notices() != 1 {
		t.Errorf("the test recorded a notice: %d", notices())
	}

	// The sales address test goes to the sales address and records nothing.
	rec = do(staff, http.MethodPost, base+"/sales-test", url.Values{})
	if loc := rec.Header().Get("Location"); loc != base+"?salestest=ok" {
		t.Fatalf("sales test: %q", loc)
	}
	if len(sent.sent) != 3 || sent.sent[2].To != "sales@aumkeeper.test" || sent.sent[2].Subject != "Test: plan orders will be sent to this address" {
		t.Errorf("sales test: %d emails", len(sent.sent))
	}
	if notices() != 1 {
		t.Errorf("the sales test recorded a notice: %d", notices())
	}
}
