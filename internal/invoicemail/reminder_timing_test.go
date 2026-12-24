package invoicemail

import (
	"context"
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

// deployMail is a mail server connection cut by a deploy: the context ends
// during the send.
type deployMail struct{ cancel context.CancelFunc }

func (d deployMail) Send(ctx context.Context, _ mail.Message) error {
	d.cancel()
	return ctx.Err()
}

// A reminder cut off by a deploy is sent by the next run (#1514).
func TestReminderCutOffByDeployIsRetried(t *testing.T) {
	today := date(2026, 12, 8)
	mm, store, sent := setup(today, invoice(7, domain.InvoiceStatusUnpaid, date(2026, 12, 7), "carl@client.test"))
	mm.Store = ctxStore{store}
	ctx, cancel := context.WithCancel(context.Background())
	mm.Mail = deployMail{cancel}
	if n, err := mm.RunReminders(ctx); err != nil || n != 0 {
		t.Fatalf("cut-off run sent %d, %v", n, err)
	}
	if len(store.claims) != 0 {
		t.Fatalf("the unsent reminder is still marked as sent: %v", store.claims)
	}
	mm.Mail = sent
	if n, err := mm.RunReminders(context.Background()); err != nil || n != 1 {
		t.Fatalf("next run sent %d, %v; want 1", n, err)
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
