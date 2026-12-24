package invoicemail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

// ctxStore refuses to work on an ended context, as the database does.
type ctxStore struct{ *fakeStore }

func (s ctxStore) ReleaseAuto(ctx context.Context, ws, inv int, kind string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fakeStore.ReleaseAuto(ctx, ws, inv, kind)
}

// deployMail is a send during which a deploy ends the app's context. Like the
// real mailer it gives up when its own context has ended.
type deployMail struct {
	stop context.CancelFunc
	to   *fakeMail
}

func (d deployMail) Send(ctx context.Context, m mail.Message) error {
	d.stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.to.Send(ctx, m)
}

// A deploy lets the reminder in hand go out and starts no other; one the mail
// server refuses is given back, and the next run sends the rest (#1514).
func TestRemindersDuringADeploy(t *testing.T) {
	today, due := date(2026, 12, 8), date(2026, 12, 7)
	mm, store, sent := setup(today, invoice(7, domain.InvoiceStatusUnpaid, due, "carl@client.test"),
		invoice(8, domain.InvoiceStatusUnpaid, due, "dora@client.test"))
	mm.Store = ctxStore{store}
	deploy := func() (int, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mm.Mail = deployMail{cancel, sent}
		return mm.RunReminders(ctx)
	}

	sent.err = errors.New("smtp: 421 try again later")
	if n, err := deploy(); err != nil || n != 0 || len(store.claims) != 0 {
		t.Fatalf("refused during a deploy: sent %d, %v, still marked as sent %v", n, err, store.claims)
	}
	sent.err = nil
	if n, err := deploy(); err != nil || n != 1 || len(store.claims) != 1 {
		t.Fatalf("deploy: sent %d, %v, claims %v; want the one in hand", n, err, store.claims)
	}
	mm.Mail = sent
	if n, err := mm.RunReminders(context.Background()); err != nil || n != 1 || len(sent.sent) != 2 {
		t.Fatalf("next run sent %d, %v, %d in all; want the other one", n, err, len(sent.sent))
	}
}

// Overdue is decided by each business's own calendar (#1515).
func TestRemindersUseEachBusinessTimeZone(t *testing.T) {
	due := date(2026, 12, 22)
	mm, store, sent := setup(due, invoice(7, domain.InvoiceStatusUnpaid, due, "carl@client.test"))
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	mm.Loc = chicago
	mm.Now = func() time.Time { return time.Date(2026, 12, 23, 6, 5, 0, 0, time.UTC) }

	// 10:05 PM on the due date in Los Angeles: not overdue.
	store.spaces[0].TimeZone = "America/Los_Angeles"
	if n, err := mm.RunReminders(context.Background()); err != nil || n != 0 {
		t.Fatalf("on the due date in Los Angeles: sent %d, %v; want none", n, err)
	}
	// A reminder sent by hand at that moment says so too.
	ctx := config.WithBusinessLocation(context.Background(), "America/Los_Angeles")
	if _, err := mm.Send(ctx, Request{WorkspaceID: 1, InvoiceID: 7, Business: "Rivera Coffee", Reminder: true, SentBy: "ana@rivera.test"}); err != nil {
		t.Fatal(err)
	}
	if body := sent.sent[0].Body; strings.Contains(body, "ago") {
		t.Errorf("reminder on the due date says it's overdue:\n%s", body)
	}

	// Without its own zone, a business keeps the app's: 12:05 AM the next day.
	store.spaces[0].TimeZone = ""
	if n, err := mm.RunReminders(context.Background()); err != nil || n != 1 {
		t.Fatalf("the day after in Chicago: sent %d, %v; want 1", n, err)
	}
}
