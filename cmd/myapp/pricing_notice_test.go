package main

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
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/lifecycle"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type flakyMailer struct {
	mu   sync.Mutex
	sent []mail.Message
	fail map[string]bool
}

func (f *flakyMailer) Send(_ context.Context, m mail.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[m.To] {
		return errors.New("550 mailbox unavailable")
	}
	f.sent = append(f.sent, m)
	return nil
}

// The notice before pricing starts (#1086), through /admin/billing on a
// real database: only platform admins see or send it, the page never
// sends, a send needs the typed phrase and a date, each business is
// emailed once, and every attempt is recorded as evidence.
func TestPricingNoticeAdminSendAndEvidence(t *testing.T) {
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
		BaseURL: "https://app.test", AdminEmails: []string{"staff@aumkeeper.test"},
	})
	mailer := &flakyMailer{fail: map[string]bool{"b@example.com": true}}
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	notifier := &lifecycle.PricingNotifier{
		Store: repository.NewPricingNoticeStore(repos), Mail: mailer, BaseURL: "https://app.test",
		ReplyTo: "help@aumkeeper.test", Now: func() time.Time { return now },
	}
	r := render.NewRenderer(loadTemplates(t), false)
	h := handlers.NewAdminBillingHandler(r, svc).WithPricingNotice(notifier)
	mux := http.NewServeMux()
	mux.Handle("/admin/billing", h)
	mux.Handle("/admin/billing/", h)

	a := newAccount(t, ctx, pool, "a@example.com")
	b := newAccount(t, ctx, pool, "b@example.com")
	staff := newAccount(t, ctx, pool, "staff@aumkeeper.test")
	for _, acct := range []domain.Account{a, b, staff} {
		acct.Role = domain.RoleOwner
	}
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
	attempts := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT u.email, n.recipient, n.status, to_char(n.effective_on, 'YYYY-MM-DD'), n.sent_by, n.error <> ''
			FROM pricing_notices n JOIN workspaces w ON w.id = n.workspace_id JOIN users u ON u.id = w.created_by ORDER BY n.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var owner, to, status, on, by string
			var hasErr bool
			if err := rows.Scan(&owner, &to, &status, &on, &by, &hasErr); err != nil {
				t.Fatal(err)
			}
			if owner != to || by != "staff@aumkeeper.test" || on != "2027-01-18" || hasErr != (status == "failed") {
				t.Errorf("evidence row %s %s %s %s %s err=%v", owner, to, status, on, by, hasErr)
			}
			out = append(out, to+":"+status)
		}
		return out
	}
	send := func(acct domain.Account, date, phrase string) string {
		t.Helper()
		return do(acct, http.MethodPost, "/admin/billing/pricing-notice", url.Values{"effective_on": {date}, "confirm": {phrase}}).Header().Get("Location")
	}

	// Not an admin: no page and no send.
	if rec := do(a, http.MethodGet, "/admin/billing", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("owner opened the admin page: %d", rec.Code)
	}
	if rec := do(a, http.MethodPost, "/admin/billing/pricing-notice", url.Values{"effective_on": {"2027-01-18"}, "confirm": {lifecycle.PricingNoticeConfirm}}); rec.Code != http.StatusNotFound {
		t.Fatalf("owner sent the notice: %d", rec.Code)
	}

	// The admin page shows counts and the email, and sends nothing.
	page := do(staff, http.MethodGet, "/admin/billing", nil).Body.String()
	for _, want := range []string{"Notice before pricing starts", "Intelligent: $69/month", "Send pricing notice", `min="2027-01-01"`, "<td>3</td>"} {
		if !strings.Contains(page, want) {
			t.Errorf("admin page missing %q", want)
		}
	}
	if strings.Contains(page, "a@example.com") {
		t.Error("admin page shows a recipient address")
	}

	// Refusals send and record nothing.
	if loc := send(staff, "2027-01-18", "yes"); loc != "/admin/billing?notice_err=phrase#pricing-notice" {
		t.Errorf("wrong phrase: %q", loc)
	}
	if loc := send(staff, "2026-12-01", lifecycle.PricingNoticeConfirm); loc != "/admin/billing?notice_err=date#pricing-notice" {
		t.Errorf("past date: %q", loc)
	}
	if loc := send(staff, "2026-12-31", lifecycle.PricingNoticeConfirm); loc != "/admin/billing?notice_err=date#pricing-notice" {
		t.Errorf("13 days of notice: %q", loc)
	}
	if len(mailer.sent) != 0 || len(attempts()) != 0 {
		t.Fatalf("refused sends mailed or recorded")
	}

	// First send: a and staff accepted, b refused by the mail server.
	if loc := send(staff, "2027-01-18", lifecycle.PricingNoticeConfirm); loc != "/admin/billing?notice_sent=2&notice_failed=1#pricing-notice" {
		t.Fatalf("first send: %q", loc)
	}
	page = do(staff, http.MethodGet, "/admin/billing?notice_sent=2&notice_failed=1", nil).Body.String()
	for _, want := range []string{"2 accepted by the mail server, 1 failed", "announced 2027-01-18", "failed before and will be retried"} {
		if !strings.Contains(page, want) {
			t.Errorf("after send, page missing %q", want)
		}
	}

	// Second send: only b is tried again. Third, after b's mailbox works: b.
	send(staff, "2027-01-18", lifecycle.PricingNoticeConfirm)
	mailer.mu.Lock()
	mailer.fail = nil
	mailer.mu.Unlock()
	if loc := send(staff, "2027-01-18", lifecycle.PricingNoticeConfirm); loc != "/admin/billing?notice_sent=1&notice_failed=0#pricing-notice" {
		t.Fatalf("retry: %q", loc)
	}
	if loc := send(staff, "2027-01-18", lifecycle.PricingNoticeConfirm); loc != "/admin/billing?notice_sent=0&notice_failed=0#pricing-notice" {
		t.Fatalf("nothing owed: %q", loc)
	}
	if len(mailer.sent) != 3 {
		t.Fatalf("each business once: %d emails", len(mailer.sent))
	}
	got := strings.Join(attempts(), " ")
	want := "a@example.com:sent b@example.com:failed staff@aumkeeper.test:sent b@example.com:failed b@example.com:sent"
	if got != want {
		t.Errorf("evidence:\n got %s\nwant %s", got, want)
	}
	sum, err := repository.NewPricingNoticeStore(repos).PricingNoticeSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Businesses != 3 || sum.Notified != 3 || sum.Owed != 0 || sum.FailedOnly != 0 || sum.InProgress != 0 || sum.LastSentAt == nil {
		t.Errorf("summary %+v", sum)
	}

	// The database itself refuses a second successful notice.
	if _, err := pool.Exec(ctx, `INSERT INTO pricing_notices (workspace_id, recipient, effective_on, status)
		VALUES ($1, 'a@example.com', '2027-01-18', 'sent')`, a.Workspace.ID); err == nil {
		t.Error("a second sent notice for one business was stored")
	}
}
