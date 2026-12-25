package digest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/mail"
)

type fakeStore struct {
	due      []Workspace
	people   map[int][]Recipient
	claims   map[string]bool
	released int
	gotToday time.Time
}

func (f *fakeStore) Due(_ context.Context, clock Clock) ([]Workspace, error) {
	var out []Workspace
	for _, w := range f.due {
		var send bool
		if w.Today, send = clock(""); send {
			f.gotToday = w.Today
			out = append(out, w)
		}
	}
	return out, nil
}
func (f *fakeStore) Recipients(_ context.Context, ws int) ([]Recipient, error) {
	return f.people[ws], nil
}
func (f *fakeStore) Claim(_ context.Context, ws, user int, day time.Time) (bool, error) {
	k := fmt.Sprint(ws, user, day.Format("2006-01-02"))
	if f.claims[k] {
		return false, nil
	}
	f.claims[k] = true
	return true, nil
}
func (f *fakeStore) Release(_ context.Context, ws, user int, day time.Time) error {
	delete(f.claims, fmt.Sprint(ws, user, day.Format("2006-01-02")))
	f.released++
	return nil
}

type fakeMail struct {
	sent []mail.Message
	err  error
}

func (f *fakeMail) Send(_ context.Context, m mail.Message) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, m)
	return nil
}

var la, _ = time.LoadLocation("America/Los_Angeles")

func busy() Workspace {
	ws := Workspace{ID: 1, Business: "Rivera Coffee",
		Tasks: Part{Count: 7, Items: []Item{{"Open the store", "Ana · due Dec 6"}, {"Count the till", "Ben · due Dec 7"}}},
		Stock: Part{Count: 1, Items: []Item{{"Oat milk", "0 left · reorder at 6"}}},
		Invoices: Part{Count: 2, Total: "$1,240.00 overdue", Items: []Item{
			{"INV-0007 · Carl Client", "$1,000.00 · 9 days late"}, {"INV-0009 · Dana", "$240.00 · 2 days late"}}},
	}
	for i := 3; i <= 7; i++ {
		ws.Tasks.Items = append(ws.Tasks.Items, Item{Title: fmt.Sprintf("Task %d", i)})
	}
	return ws
}

func TestCompose(t *testing.T) {
	today := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	msg, ok := Compose(busy(), Recipient{Email: "ana@rivera.test", Prefs: AllOn}, "https://aumkeeper.test/", today)
	if !ok {
		t.Fatal("busy business should send")
	}
	if msg.Subject != "Rivera Coffee: 7 overdue tasks, 1 product to restock and 2 overdue invoices" {
		t.Errorf("subject %q", msg.Subject)
	}
	for _, want := range []string{
		"at Rivera Coffee today, Tuesday, December 8",
		"Overdue tasks (7)\n- Open the store (Ana · due Dec 6)",
		"- Task 5\n- and 2 more\nSee all tasks: https://aumkeeper.test/tasks",
		"Running low (1)\n- Oat milk (0 left · reorder at 6)",
		"https://aumkeeper.test/products?show=restock",
		"Overdue invoices (2) · $1,240.00 overdue",
		"https://aumkeeper.test/notifications",
	} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("body missing %q:\n%s", want, msg.Body)
		}
	}
	if strings.Contains(msg.Body, "Task 6") {
		t.Error("lists at most MaxItems per part")
	}

	// Only invoices wanted.
	msg, ok = Compose(busy(), Recipient{Email: "a@b.test", Prefs: Prefs{Invoices: true}}, "https://x.test", today)
	if !ok || msg.Subject != "Rivera Coffee: 2 overdue invoices" || strings.Contains(msg.Body, "Overdue tasks") {
		t.Errorf("invoices only: %q\n%s", msg.Subject, msg.Body)
	}
	// Wants only stock, but nothing is low: no email.
	quiet := busy()
	quiet.Stock = Part{}
	if _, ok := Compose(quiet, Recipient{Prefs: Prefs{Stock: true}}, "https://x.test", today); ok {
		t.Error("nothing wanted to act on: no email")
	}
	if _, ok := Compose(busy(), Recipient{}, "https://x.test", today); ok {
		t.Error("all parts off: no email")
	}
	evil := busy()
	evil.Business = "Evil\r\nBcc: x@y.test"
	msg, _ = Compose(evil, Recipient{Prefs: AllOn}, "https://x.test", today)
	if strings.ContainsAny(msg.Subject, "\r\n") {
		t.Errorf("subject must stay one line: %q", msg.Subject)
	}
}

func TestRunOnce(t *testing.T) {
	store := &fakeStore{claims: map[string]bool{}, due: []Workspace{busy()}, people: map[int][]Recipient{1: {
		{UserID: 10, Email: "owner@rivera.test", Prefs: AllOn},
		{UserID: 11, Email: "admin@rivera.test", Prefs: Prefs{}}, // turned it all off
		{UserID: 12, Email: "stock@rivera.test", Prefs: Prefs{Stock: true}},
	}}}
	m := &fakeMail{}
	now := time.Date(2026, 12, 8, 6, 30, 0, 0, la)
	s := &Sender{Store: store, Mail: m, BaseURL: "https://x.test", Loc: la, Now: func() time.Time { return now }}

	if n, _ := s.RunOnce(context.Background()); n != 0 {
		t.Fatalf("before %d:00 nothing goes out, sent %d", SendHour, n)
	}
	now = time.Date(2026, 12, 8, 23, 30, 0, 0, la) // already Dec 9 in UTC
	n, err := s.RunOnce(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("sent %d, err %v; want owner and stock-only admin", n, err)
	}
	if !store.gotToday.Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("today should be the local date, got %v", store.gotToday)
	}
	if m.sent[0].To != "owner@rivera.test" || m.sent[1].To != "stock@rivera.test" || m.sent[1].Subject != "Rivera Coffee: 1 product to restock" {
		t.Errorf("sent %+v", m.sent)
	}
	if n, _ := s.RunOnce(context.Background()); n != 0 {
		t.Fatalf("second run the same day sent %d", n)
	}
	now = now.Add(9 * time.Hour) // next morning, 8:30
	if n, _ := s.RunOnce(context.Background()); n != 2 {
		t.Fatalf("next day sent %d, want 2", n)
	}
}

func TestRunOnceRetriesAndReady(t *testing.T) {
	store := &fakeStore{claims: map[string]bool{}, due: []Workspace{busy()},
		people: map[int][]Recipient{1: {{UserID: 10, Email: "o@x.test", Prefs: AllOn}}}}
	m := &fakeMail{err: errors.New("smtp down")}
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, la)
	s := &Sender{Store: store, Mail: m, BaseURL: "https://x.test", Loc: la, Now: func() time.Time { return now }}
	if n, _ := s.RunOnce(context.Background()); n != 0 || store.released != 1 {
		t.Fatalf("failure: n %d released %d", n, store.released)
	}
	m.err = nil
	if n, _ := s.RunOnce(context.Background()); n != 1 {
		t.Fatalf("retry sent %d", n)
	}
	// One the mail server may have taken is not sent again.
	store.claims, store.released, m.err = map[string]bool{}, 0, fmt.Errorf("smtp send: %w", mail.ErrUnconfirmed)
	s.RunOnce(context.Background())
	m.err = nil
	if n, _ := s.RunOnce(context.Background()); n != 0 || store.released != 0 {
		t.Fatalf("unconfirmed digest: sent again %d, released %d", n, store.released)
	}
	for name, bad := range map[string]*Sender{
		"nil":      nil,
		"mail off": {Store: store, Mail: mail.Disabled{}, BaseURL: "https://x.test"},
		"no url":   {Store: store, Mail: m},
	} {
		if bad.Ready() {
			t.Errorf("%s: Ready", name)
		}
		if n, err := bad.RunOnce(context.Background()); n != 0 || err != nil {
			t.Errorf("%s: %d %v", name, n, err)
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

// A deploy lets the digest in hand go out and starts no other; the next run
// sends the rest (#1514).
func TestRunOnceDuringADeploy(t *testing.T) {
	store := &fakeStore{claims: map[string]bool{}, due: []Workspace{busy()}, people: map[int][]Recipient{1: {
		{UserID: 10, Email: "owner@rivera.test", Prefs: AllOn}, {UserID: 11, Email: "admin@rivera.test", Prefs: AllOn}}}}
	m := &fakeMail{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Sender{Store: store, Mail: deployMail{cancel, m}, BaseURL: "https://x.test", Loc: la,
		Now: func() time.Time { return time.Date(2026, 12, 8, 9, 0, 0, 0, la) }}
	if n, err := s.RunOnce(ctx); err != nil || n != 1 || len(store.claims) != 1 {
		t.Fatalf("deploy: sent %d, %v, claims %v; want the one in hand", n, err, store.claims)
	}
	s.Mail = m
	if n, err := s.RunOnce(context.Background()); err != nil || n != 1 || len(m.sent) != 2 {
		t.Fatalf("next run sent %d, %v, %d in all; want the other one", n, err, len(m.sent))
	}
}
