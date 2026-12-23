package pickupmail

import (
	"bytes"
	"context"
	"log"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestQuoteAlertQueue (#1311): a quote request's owner alert rides the
// pickup email queue. A failed first send is retried by the background
// sender; an alert whose first attempt never ran (a restart) is still sent;
// an alert is never sent twice, and one interrupted mid-send stops for a
// person instead of going out again. Neither the email nor the logs carry
// the customer's details or the owner's address.
func TestQuoteAlertQueue(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	accounts := repository.NewAccountRepository(repository.New(pool))
	owner, err := accounts.UpsertUser(ctx, "quote-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: "Quote shop"})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws.ID, repository.Storefront{WorkspaceID: ws.ID, Slug: "quote-shop",
		DisplayName: "Quote Shop", Enabled: true, ContactEmail: "public-contact@example.test"}); err != nil {
		t.Fatal(err)
	}
	customer := []string{"Ana Customer", "ana.customer@example.test", "555-010-0199", "cracked storefront window"}
	ask := func(token string) int64 {
		t.Helper()
		id, repeat, err := repository.CreateServiceInquiry(ctx, pool, repository.NewInquiry{WorkspaceID: ws.ID,
			Name: customer[0], Email: customer[1], Phone: customer[2], Message: customer[3], Token: strings.Repeat(token, 20)}, repository.InquiryCaps{})
		if err != nil || repeat {
			t.Fatalf("create inquiry: repeat=%t, %v", repeat, err)
		}
		return id
	}
	state := func(inquiryID int64) (status, reason string, attempts int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT status, reason, attempts FROM pickup_notifications WHERE inquiry_id = $1`,
			inquiryID).Scan(&status, &reason, &attempts); err != nil {
			t.Fatalf("inquiry %d alert: %v", inquiryID, err)
		}
		return
	}
	now := time.Now()
	mailer := &fakeMailer{}
	sender := &Sender{DB: pool, Mail: mailer, BaseURL: "https://app.test", Now: func() time.Time { return now }}
	runOnce := func() int {
		t.Helper()
		n, err := sender.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The first send is deferred by the mail server: it stays queued.
	first := ask("a")
	mailer.errs = []error{&textproto.Error{Code: 451, Msg: "try later"}}
	if out, ok := DeliverQuoteAlertNow(ctx, pool, mailer, "https://app.test", ws.ID, first); !ok || out.Status != repository.PickupMailPending {
		t.Fatalf("deferred first send: %+v ok=%v", out, ok)
	}
	if status, reason, attempts := state(first); status != "pending" || reason != "deferred" || attempts != 1 {
		t.Fatalf("after deferral: %s %s %d", status, reason, attempts)
	}
	if n := runOnce(); n != 0 || mailer.count("New quote request") != 0 {
		t.Fatalf("retried before its backoff: %d", n)
	}

	// After the backoff the sender retries it, once.
	now = time.Now().Add(2 * time.Minute)
	if n := runOnce(); n != 1 || mailer.count("New quote request") != 1 {
		t.Fatalf("retry sent %d, total %d", n, mailer.count("New quote request"))
	}
	if status, _, attempts := state(first); status != "accepted" || attempts != 2 {
		t.Fatalf("after retry: %s %d", status, attempts)
	}
	got := mailer.sent[0]
	want := ComposeQuoteAlert("quote-owner@example.test", "https://app.test")
	if got.To != want.To || got.Subject != want.Subject || got.Body != want.Body || got.ReplyTo != "" {
		t.Fatalf("alert changed: %+v", got)
	}

	// Never twice: neither the sender nor a second immediate attempt resends.
	now = now.Add(time.Hour)
	if n := runOnce(); n != 0 {
		t.Fatalf("sender resent %d", n)
	}
	if _, ok := DeliverQuoteAlertNow(ctx, pool, mailer, "https://app.test", ws.ID, first); ok {
		t.Fatal("an accepted alert was claimed again")
	}
	if mailer.count("New quote request") != 1 {
		t.Fatalf("sent %d copies", mailer.count("New quote request"))
	}

	// A restart before the first attempt: the sender still sends it.
	second := ask("b")
	now = time.Now().Add(2 * time.Minute)
	if n := runOnce(); n != 1 || mailer.count("New quote request") != 2 {
		t.Fatalf("queued alert after restart: sent %d", n)
	}
	if status, _, _ := state(second); status != "accepted" {
		t.Fatalf("after restart: %s", status)
	}

	// A restart mid-send: the outcome is unknown, so it is not sent again.
	third := ask("c")
	if _, err := repository.ClaimQuoteAlert(ctx, pool, ws.ID, third, time.Now()); err != nil {
		t.Fatal(err)
	}
	now = time.Now().Add(repository.PickupMailLease + time.Minute)
	if n := runOnce(); n != 0 || mailer.count("New quote request") != 2 {
		t.Fatalf("interrupted alert resent: %d", n)
	}
	if status, reason, _ := state(third); status != "failed" || reason != "unconfirmed" {
		t.Fatalf("interrupted: %s %s", status, reason)
	}

	for _, m := range mailer.sent {
		if m.To != "quote-owner@example.test" {
			t.Errorf("alert sent to %q", m.To)
		}
		for _, c := range customer {
			if strings.Contains(m.Subject+m.Body+m.ReplyTo, c) {
				t.Errorf("alert carries customer detail %q", c)
			}
		}
	}
	for _, c := range append(customer, "quote-owner@example.test", "public-contact@example.test") {
		if strings.Contains(logs.String(), c) {
			t.Errorf("logs carry %q", c)
		}
	}
}
