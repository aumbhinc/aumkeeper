package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

type fakeStore struct {
	due      []TrialCandidate
	claimed  map[string]bool
	released []string
}

func key(ws int, kind string) string { return kind + ":" + string(rune('0'+ws)) }

func (f *fakeStore) DueTrialEmails(context.Context, time.Time) ([]TrialCandidate, error) {
	return f.due, nil
}

func (f *fakeStore) ClaimTrialEmail(_ context.Context, ws int, kind string) (bool, error) {
	k := key(ws, kind)
	if f.claimed[k] {
		return false, nil
	}
	f.claimed[k] = true
	return true, nil
}

func (f *fakeStore) ReleaseTrialEmail(_ context.Context, ws int, kind string) error {
	k := key(ws, kind)
	delete(f.claimed, k)
	f.released = append(f.released, k)
	return nil
}

type fakeMail struct {
	sent []mail.Message
	fail map[string]bool // by recipient
}

func (f *fakeMail) Send(_ context.Context, m mail.Message) error {
	if f.fail[m.To] {
		return errors.New("smtp down")
	}
	f.sent = append(f.sent, m)
	return nil
}

var la, _ = time.LoadLocation("America/Los_Angeles")

func newMailer(store TrialStore, m mail.Mailer, now time.Time) *TrialMailer {
	return &TrialMailer{Store: store, Mail: m, BaseURL: "https://aumkeeper.test/", ReplyTo: "help@aumkeeper.test",
		Loc: la, Now: func() time.Time { return now }}
}

func TestRunOnceSendsEachEmailOnce(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, la)
	store := &fakeStore{claimed: map[string]bool{}, due: []TrialCandidate{
		{WorkspaceID: 1, BusinessName: "Rivera Coffee", OwnerEmail: "ana@rivera.test", Kind: KindTrialEnding,
			TrialEndsAt: time.Date(2026, 12, 11, 9, 0, 0, 0, la), Activation: domain.Activation{true, true}},
		{WorkspaceID: 2, BusinessName: "Kim Tools", OwnerEmail: "kim@tools.test", Kind: KindTrialEnded,
			TrialEndsAt: time.Date(2026, 12, 7, 9, 0, 0, 0, la)},
	}}
	m := &fakeMail{}
	tm := newMailer(store, m, now)

	n, err := tm.RunOnce(context.Background())
	if err != nil || n != 2 || len(m.sent) != 2 {
		t.Fatalf("first run: sent %d, err %v", n, err)
	}
	ending, ended := m.sent[0], m.sent[1]
	if ending.To != "ana@rivera.test" || ending.Subject != "Your AumKeeper trial ends in 3 days" || ending.ReplyTo != "help@aumkeeper.test" {
		t.Errorf("reminder header %+v", ending)
	}
	for _, want := range []string{"Rivera Coffee ends on Friday, December 11", "$69 a month", "https://aumkeeper.test/billing",
		"pay in person", "rate a finished task", "https://aumkeeper.test/performance", "Just reply to this email"} {
		if !strings.Contains(ending.Body, want) {
			t.Errorf("reminder body missing %q:\n%s", want, ending.Body)
		}
	}
	// Free is forever (#730): neither email may say saving stops.
	for _, msg := range []string{ending.Body, ended.Body} {
		if strings.Contains(strings.ToLower(msg), "saving") || !strings.Contains(msg, "on Free") {
			t.Errorf("trial email must say the business stays on Free:\n%s", msg)
		}
	}
	if ended.Subject != "Your AumKeeper trial has ended. Nothing was deleted" || !strings.Contains(ended.Body, "ended on Monday, December 7") ||
		!strings.Contains(ended.Body, "Everything you added is still there") {
		t.Errorf("follow-up %q:\n%s", ended.Subject, ended.Body)
	}

	// The store still lists them (another machine's view), but the claims
	// stop a second send.
	if n, _ := tm.RunOnce(context.Background()); n != 0 || len(m.sent) != 2 {
		t.Fatalf("second run sent %d more", n)
	}
}

func TestRunOnceRetriesFailedSends(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, la)
	store := &fakeStore{claimed: map[string]bool{}, due: []TrialCandidate{
		{WorkspaceID: 3, OwnerEmail: "x@shop.test", Kind: KindTrialEnding, TrialEndsAt: now.Add(30 * time.Hour)},
	}}
	m := &fakeMail{fail: map[string]bool{"x@shop.test": true}}
	tm := newMailer(store, m, now)
	if n, err := tm.RunOnce(context.Background()); n != 0 || err != nil || len(store.released) != 1 {
		t.Fatalf("failed send: n %d err %v released %v", n, err, store.released)
	}
	m.fail = nil
	if n, _ := tm.RunOnce(context.Background()); n != 1 {
		t.Fatalf("retry sent %d, want 1", n)
	}
	if got := m.sent[0].Subject; got != "Your AumKeeper trial ends tomorrow" {
		t.Errorf("subject %q", got)
	}
	if !strings.Contains(m.sent[0].Body, "for your business ends") {
		t.Errorf("blank business name should read naturally:\n%s", m.sent[0].Body)
	}
}

// unconfirmedMail is a mail server that takes messages without saying so.
type unconfirmedMail struct{ taken int }

func (u *unconfirmedMail) Send(context.Context, mail.Message) error {
	u.taken++
	return fmt.Errorf("smtp send: %w", mail.ErrUnconfirmed)
}

func TestUnconfirmedTrialEmailIsNotSentAgain(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, la)
	store := &fakeStore{claimed: map[string]bool{}, due: []TrialCandidate{
		{WorkspaceID: 3, OwnerEmail: "x@shop.test", Kind: KindTrialEnding, TrialEndsAt: now.Add(30 * time.Hour)},
	}}
	tm, server := newMailer(store, &fakeMail{}, now), &unconfirmedMail{}
	tm.Mail = server
	for range 2 {
		tm.RunOnce(context.Background())
	}
	if server.taken != 1 || len(store.released) != 0 {
		t.Fatalf("handed over %d times, released %v; want once and kept", server.taken, store.released)
	}
}

func TestNotReadyDoesNothing(t *testing.T) {
	store := &fakeStore{claimed: map[string]bool{}, due: []TrialCandidate{{WorkspaceID: 1, OwnerEmail: "a@b.test", Kind: KindTrialEnded}}}
	for name, tm := range map[string]*TrialMailer{
		"nil":             nil,
		"mail not set up": {Store: store, Mail: mail.Disabled{}, BaseURL: "https://x.test"},
		"no base url":     {Store: store, Mail: &fakeMail{}},
	} {
		if tm.Ready() {
			t.Errorf("%s: Ready", name)
		}
		if n, err := tm.RunOnce(context.Background()); n != 0 || err != nil {
			t.Errorf("%s: sent %d, err %v", name, n, err)
		}
	}
	if len(store.claimed) != 0 {
		t.Error("nothing should be claimed when emails can't go out")
	}
}

func TestComposeWithoutReplyTo(t *testing.T) {
	tm := &TrialMailer{BaseURL: "https://aumkeeper.test", Loc: la}
	msg := tm.Compose(TrialCandidate{OwnerEmail: "a@b.test", Kind: KindTrialEnding,
		TrialEndsAt: time.Date(2026, 12, 9, 9, 0, 0, 0, la),
		Activation:  domain.Activation{true, true, true, true, true}}, time.Date(2026, 12, 8, 23, 0, 0, 0, la))
	if strings.Contains(msg.Body, "reply to this email") || !strings.Contains(msg.Body, "https://aumkeeper.test/help") {
		t.Errorf("without a reply-to, point to help:\n%s", msg.Body)
	}
	if strings.Contains(msg.Body, "one thing worth trying") {
		t.Errorf("only payment left: no extra step to suggest:\n%s", msg.Body)
	}
	if msg.Subject != "Your AumKeeper trial ends tomorrow" {
		t.Errorf("subject %q", msg.Subject)
	}
}

func TestWhenLeft(t *testing.T) {
	now := time.Date(2026, 3, 7, 22, 0, 0, 0, la) // DST starts Mar 8
	for end, want := range map[time.Time]string{
		time.Date(2026, 3, 7, 23, 0, 0, 0, la):  "today",
		time.Date(2026, 3, 8, 9, 0, 0, 0, la):   "tomorrow",
		time.Date(2026, 3, 10, 1, 0, 0, 0, la):  "in 3 days",
		time.Date(2026, 3, 9, 23, 59, 0, 0, la): "in 2 days",
	} {
		if got := whenLeft(end, now, la); got != want {
			t.Errorf("whenLeft(%v) = %q, want %q", end, got, want)
		}
	}
}

func TestRunStopsWithContext(t *testing.T) {
	store := &fakeStore{claimed: map[string]bool{}}
	tm := newMailer(store, &fakeMail{}, time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tm.Run(ctx, time.Millisecond, time.Millisecond); close(done) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop when its context ended")
	}
}

// Card checkout stays off by founder order, so the trial emails may offer a
// card only when it is actually set up (#1151).
func TestComposeOffersCardOnlyWhenConfigured(t *testing.T) {
	ends := time.Date(2026, 12, 9, 9, 0, 0, 0, la)
	now := time.Date(2026, 12, 8, 23, 0, 0, 0, la)
	for _, kind := range []string{KindTrialEnding, KindTrialEnded} {
		c := TrialCandidate{OwnerEmail: "a@b.test", Kind: kind, TrialEndsAt: ends,
			Activation: domain.Activation{true, true, true, true, true}}
		off := (&TrialMailer{BaseURL: "https://aumkeeper.test", Loc: la}).Compose(c, now)
		if strings.Contains(strings.ToLower(off.Body), "card") || !strings.Contains(off.Body, "pay in person") {
			t.Errorf("%s, card off: must offer paying in person only:\n%s", kind, off.Body)
		}
		on := (&TrialMailer{BaseURL: "https://aumkeeper.test", Loc: la, CardPayments: true}).Compose(c, now)
		if !strings.Contains(strings.ToLower(on.Body), "pay by card") || !strings.Contains(on.Body, "pay in person") {
			t.Errorf("%s, card on: must offer both:\n%s", kind, on.Body)
		}
	}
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

// A deploy lets the email in hand go out and starts no other; the next run
// sends the rest (#1514).
func TestRunOnceDuringADeploy(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, la)
	store := &fakeStore{claimed: map[string]bool{}, due: []TrialCandidate{
		{WorkspaceID: 1, OwnerEmail: "ana@rivera.test", Kind: KindTrialEnded, TrialEndsAt: now.AddDate(0, 0, -1)},
		{WorkspaceID: 2, OwnerEmail: "kim@tools.test", Kind: KindTrialEnded, TrialEndsAt: now.AddDate(0, 0, -1)}}}
	m := &fakeMail{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if n, err := newMailer(store, deployMail{cancel, m}, now).RunOnce(ctx); err != nil || n != 1 || len(store.claimed) != 1 {
		t.Fatalf("deploy: sent %d, %v, claims %v; want the one in hand", n, err, store.claimed)
	}
	if n, err := newMailer(store, m, now).RunOnce(context.Background()); err != nil || n != 1 || len(m.sent) != 2 {
		t.Fatalf("next run sent %d, %v, %d in all; want the other one", n, err, len(m.sent))
	}
}
