package aum

import (
	"context"
	"fmt"
	"testing"

	"aumkeeper/internal/mail"
)

// stopMail stops the worker during its first send, as a deploy does. Like a
// real mail server connection, a send fails once its context has ended.
type stopMail struct {
	stop context.CancelFunc
	sent int
}

func (m *stopMail) Send(ctx context.Context, _ mail.Message) error {
	m.stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.sent++
	return nil
}

// A mailer stopped mid-run must leave the notices it has not started
// unclaimed. A claimed notice is never emailed again.
func TestStoppedNoticeMailerLeavesUnsentNotices(t *testing.T) {
	f := newFixture(t, "aum_notice_stop")
	ctx := context.Background()
	eng := f.engine(t, nil)
	for i := range 3 {
		if _, _, _, err := eng.Submit(ctx, f.a.asMember(), fmt.Sprintf("notice-stop-%03d", i),
			Plan{Title: "Count stock", Steps: []Step{{Ref: "ok", Approval: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	eng.Wait()
	if n := f.notices(t, `emailed_at IS NULL`); n != 3 {
		t.Fatalf("notices waiting = %d, want 3", n)
	}

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	box := &stopMail{stop: stop}
	mailer := &NoticeMailer{Store: NewPGNotices(f.pool), Mail: box}
	if n, err := mailer.RunOnce(runCtx); err != nil || n != 1 {
		t.Fatalf("stopped run sent %d, %v; want the one already started", n, err)
	}
	if n := f.notices(t, `emailed_at IS NULL`); n != 2 {
		t.Fatalf("notices still waiting = %d, want 2", n)
	}
	// The next worker sends the rest.
	if n, err := mailer.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("next run sent %d, %v; want 2", n, err)
	}
}
