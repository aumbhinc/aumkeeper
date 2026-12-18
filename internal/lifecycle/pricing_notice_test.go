package lifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

type fakeNoticeStore struct {
	owed     []PricingNoticeCandidate
	sent     map[int]bool
	attempts []string // "ws:status"
	nextID   int64
	byID     map[int64]int
}

func (f *fakeNoticeStore) OwedPricingNotices(context.Context) ([]PricingNoticeCandidate, error) {
	var out []PricingNoticeCandidate
	for _, c := range f.owed {
		if !f.sent[c.WorkspaceID] {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeNoticeStore) ClaimPricingNotice(_ context.Context, c PricingNoticeCandidate, _ time.Time, _ string) (int64, bool, error) {
	if f.sent[c.WorkspaceID] {
		return 0, false, nil
	}
	f.nextID++
	f.byID[f.nextID] = c.WorkspaceID
	return f.nextID, true, nil
}

func (f *fakeNoticeStore) FinishPricingNotice(_ context.Context, id int64, sendErr error) error {
	ws := f.byID[id]
	if sendErr == nil {
		f.sent[ws] = true
		f.attempts = append(f.attempts, string(rune('0'+ws))+":sent")
	} else {
		f.attempts = append(f.attempts, string(rune('0'+ws))+":failed")
	}
	return nil
}

func (f *fakeNoticeStore) PricingNoticeSummary(context.Context) (PricingNoticeSummary, error) {
	return PricingNoticeSummary{}, nil
}

func newNotifier(store PricingNoticeStore, m mail.Mailer, now time.Time) *PricingNotifier {
	return &PricingNotifier{Store: store, Mail: m, BaseURL: "https://app.test/", ReplyTo: "help@app.test", Loc: la,
		Now: func() time.Time { return now }}
}

func TestPricingNoticeRefusesWithoutPhraseOrDate(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, la)
	store := &fakeNoticeStore{owed: []PricingNoticeCandidate{{WorkspaceID: 1, Recipient: "a@x.test"}}, sent: map[int]bool{}, byID: map[int64]int{}}
	m := &fakeMail{}
	n := newNotifier(store, m, now)
	for _, tc := range []struct {
		date, phrase string
		want         error
	}{
		{"2027-01-18", "", ErrPricingNoticePhrase},
		{"2027-01-18", "send it", ErrPricingNoticePhrase},
		{"2026-12-17", PricingNoticeConfirm, ErrPricingNoticeDate},
		{"2026-12-18", PricingNoticeConfirm, ErrPricingNoticeDate}, // today: no notice at all
		{"2026-12-31", PricingNoticeConfirm, ErrPricingNoticeDate}, // 13 days
		{"18/01/2027", PricingNoticeConfirm, ErrPricingNoticeDate},
		{"", PricingNoticeConfirm, ErrPricingNoticeDate},
	} {
		if _, _, err := n.Send(context.Background(), tc.date, tc.phrase, "staff@app.test"); !errors.Is(err, tc.want) {
			t.Errorf("Send(%q, %q) = %v, want %v", tc.date, tc.phrase, err, tc.want)
		}
	}
	off := newNotifier(store, mail.Disabled{}, now)
	if _, _, err := off.Send(context.Background(), "2027-01-18", PricingNoticeConfirm, "s"); !errors.Is(err, ErrPricingNoticeOff) {
		t.Errorf("disabled mail: %v", err)
	}
	if len(m.sent) != 0 || len(store.attempts) != 0 {
		t.Fatalf("refused sends still mailed or recorded: %v %v", m.sent, store.attempts)
	}
	// Fourteen days from today is the first day allowed.
	if _, _, err := n.Send(context.Background(), "2027-01-01", " Send Pricing Notice ", "s"); err != nil {
		t.Fatalf("14 days: %v", err)
	}
}

func TestPricingNoticeOncePerBusinessAndRetriesFailures(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, la)
	store := &fakeNoticeStore{owed: []PricingNoticeCandidate{
		{WorkspaceID: 1, BusinessName: "Corner Deli", Recipient: "a@x.test"},
		{WorkspaceID: 2, BusinessName: "Main St Market", Recipient: "b@x.test"},
	}, sent: map[int]bool{}, byID: map[int64]int{}}
	m := &fakeMail{fail: map[string]bool{"b@x.test": true}}
	n := newNotifier(store, m, now)

	sent, failed, err := n.Send(context.Background(), "2027-01-18", PricingNoticeConfirm, "staff@app.test")
	if err != nil || sent != 1 || failed != 1 {
		t.Fatalf("first send: %d sent, %d failed, %v", sent, failed, err)
	}
	sent, failed, err = n.Send(context.Background(), "2027-01-18", PricingNoticeConfirm, "staff@app.test")
	if err != nil || sent != 0 || failed != 1 {
		t.Fatalf("second send while b still fails: %d sent, %d failed, %v", sent, failed, err)
	}
	m.fail = nil
	sent, failed, err = n.Send(context.Background(), "2027-01-18", PricingNoticeConfirm, "staff@app.test")
	if err != nil || sent != 1 || failed != 0 {
		t.Fatalf("retry: %d sent, %d failed, %v", sent, failed, err)
	}
	if len(m.sent) != 2 || m.sent[0].To != "a@x.test" || m.sent[1].To != "b@x.test" {
		t.Fatalf("each business once: %+v", m.sent)
	}
	if got := strings.Join(store.attempts, " "); got != "1:sent 2:failed 2:failed 2:sent" {
		t.Errorf("evidence = %q", got)
	}
	sent, _, _ = n.Send(context.Background(), "2027-01-18", PricingNoticeConfirm, "staff@app.test")
	if sent != 0 || len(m.sent) != 2 {
		t.Errorf("a fourth send mailed again")
	}
}

func TestPricingNoticeComposeUsesCatalog(t *testing.T) {
	n := newNotifier(nil, nil, time.Now())
	msg := n.Compose(PricingNoticeCandidate{BusinessName: "Corner Deli", Recipient: "a@x.test"},
		time.Date(2027, 1, 18, 0, 0, 0, 0, la))
	if msg.To != "a@x.test" || msg.ReplyTo != "help@app.test" || msg.Subject != "AumKeeper pricing starts January 18" {
		t.Errorf("headers: %+v", msg)
	}
	for _, want := range []string{
		"Monday, January 18, 2027",
		"Nothing is charged unless you choose a paid plan",
		"Free: $0",
		"Intelligent: $69/month",
		"Corner Deli moves to Free on that day, or when its included month of Intelligent ends if that is later",
		"nothing you added is deleted",
		"No card is charged automatically",
		"https://app.test/billing",
	} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("body missing %q:\n%s", want, msg.Body)
		}
	}
	// Specialist as the catalog has it: coming later while hidden, its
	// own price once on sale.
	if !strings.Contains(msg.Body, "Specialist: coming later.") || strings.Contains(msg.Body, "$690") {
		t.Errorf("Specialist while coming soon:\n%s", msg.Body)
	}
	domain.SpecialistComingSoon = false
	defer func() { domain.SpecialistComingSoon = true }()
	msg = n.Compose(PricingNoticeCandidate{Recipient: "a@x.test"}, time.Date(2027, 1, 18, 0, 0, 0, 0, la))
	if !strings.Contains(msg.Body, "Specialist: $690/week per location") || !strings.Contains(msg.Body, "your business moves to Free") {
		t.Errorf("Specialist on sale:\n%s", msg.Body)
	}
}

// A request cancelled part way records the attempt in flight and claims no
// more, so no row is left "sending" and nobody is emailed after the cancel.
func TestPricingNoticeCancelledRequestLeavesNothingSending(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, la)
	store := &ctxCheckingStore{fakeNoticeStore: fakeNoticeStore{owed: []PricingNoticeCandidate{
		{WorkspaceID: 1, Recipient: "a@x.test"},
		{WorkspaceID: 2, Recipient: "b@x.test"},
	}, sent: map[int]bool{}, byID: map[int64]int{}}}
	ctx, cancel := context.WithCancel(context.Background())
	m := &cancellingMail{cancel: cancel}
	n := newNotifier(store, m, now)

	sent, failed, err := n.Send(ctx, "2027-01-18", PricingNoticeConfirm, "s")
	if !errors.Is(err, context.Canceled) || sent != 0 || failed != 1 {
		t.Fatalf("cancelled send: %d sent, %d failed, %v", sent, failed, err)
	}
	if len(m.to) != 1 || len(store.attempts) != 1 || store.attempts[0] != "1:failed" {
		t.Fatalf("after cancel: mailed %v, recorded %v", m.to, store.attempts)
	}
}

// ctxCheckingStore refuses to record with a cancelled context, as a real
// database call would.
type ctxCheckingStore struct{ fakeNoticeStore }

func (s *ctxCheckingStore) FinishPricingNotice(ctx context.Context, id int64, sendErr error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fakeNoticeStore.FinishPricingNotice(ctx, id, sendErr)
}

// cancellingMail cancels the request during the first send, the way a
// request deadline can.
type cancellingMail struct {
	cancel context.CancelFunc
	to     []string
}

func (m *cancellingMail) Send(ctx context.Context, msg mail.Message) error {
	m.to = append(m.to, msg.To)
	m.cancel()
	return ctx.Err()
}
