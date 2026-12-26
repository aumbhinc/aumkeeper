package invoicemail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

type fakeStore struct {
	sent     []Sent
	claims   map[string]bool
	released int
	spaces   []Workspace
}

func (f *fakeStore) Claim(ctx context.Context, s Sent) (int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	for _, p := range f.sent {
		if p.InvoiceID == s.InvoiceID && p.Kind == s.Kind && p.To == s.To && s.SentAt.Sub(p.SentAt) < RepeatWindow {
			return 0, false, nil
		}
	}
	f.sent = append(f.sent, s)
	return int64(len(f.sent)), true, nil
}
func (f *fakeStore) Release(ctx context.Context, _ int, id int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.sent = append(f.sent[:id-1], f.sent[id:]...)
	return nil
}
func (f *fakeStore) ClaimAuto(_ context.Context, ws, inv int, kind, _ string) (bool, error) {
	k := fmt.Sprint(ws, inv, kind)
	if f.claims[k] {
		return false, nil
	}
	f.claims[k] = true
	return true, nil
}
func (f *fakeStore) ReleaseAuto(_ context.Context, ws, inv int, kind string) error {
	delete(f.claims, fmt.Sprint(ws, inv, kind))
	f.released++
	return nil
}
func (f *fakeStore) ReminderWorkspaces(context.Context) ([]Workspace, error) { return f.spaces, nil }

type fakeInvoices struct{ byWS map[int][]domain.Invoice }

func (f *fakeInvoices) ListInvoices(_ context.Context, ws int, _ ...int) ([]domain.Invoice, error) {
	return f.byWS[ws], nil
}
func (f *fakeInvoices) PDF(_ context.Context, ws, id int, business string) (string, []byte, error) {
	return fmt.Sprintf("inv-%d.pdf", id), []byte("%PDF " + business), nil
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

type countLimit struct{ n, max int }

func (c *countLimit) Allow(string) bool { c.n++; return c.n <= c.max }

func invoice(id int, status string, due time.Time, email string) domain.Invoice {
	return domain.Invoice{ID: id, WorkspaceID: 1, Number: id, Status: status, Amount: 120, DueDate: due,
		IssueDate: due.AddDate(0, 0, -30),
		Customer:  domain.Customer{FirstName: "Carl", Email: email}}
}

func setup(today time.Time, invoices ...domain.Invoice) (*Mailer, *fakeStore, *fakeMail) {
	store := &fakeStore{claims: map[string]bool{}, spaces: []Workspace{{ID: 1, Name: "Rivera Coffee", ReplyTo: "owner@rivera.test"}}}
	m := &fakeMail{}
	return &Mailer{
		Store: store, Mail: m, Limit: &countLimit{max: 100},
		Invoices: &fakeInvoices{byWS: map[int][]domain.Invoice{1: invoices}},
		Now:      func() time.Time { return today.Add(15 * time.Hour) },
	}, store, m
}

func TestSendInvoice(t *testing.T) {
	today := date(2026, 12, 8)
	mm, store, m := setup(today, invoice(7, domain.InvoiceStatusUnpaid, date(2026, 12, 30), "carl@client.test"))
	to, err := mm.Send(context.Background(), Request{WorkspaceID: 1, InvoiceID: 7, Business: "Rivera Coffee",
		Message: "Thanks for the order!", SentBy: "ana@rivera.test"})
	if err != nil || to != "carl@client.test" {
		t.Fatalf("send: %q %v", to, err)
	}
	msg := m.sent[0]
	if msg.Subject != "Invoice INV-0007 from Rivera Coffee" || msg.FromName != "Rivera Coffee via AumKeeper" || msg.ReplyTo != "ana@rivera.test" {
		t.Errorf("header %+v", msg)
	}
	for _, want := range []string{"Hi Carl,", "Thanks for the order!", "invoice INV-0007 for $120.00, due by December 30, 2026", "Just reply to this email", "\nRivera Coffee\n"} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("body missing %q:\n%s", want, msg.Body)
		}
	}
	if len(msg.Attachments) != 1 || msg.Attachments[0].Name != "inv-7.pdf" || msg.Attachments[0].ContentType != "application/pdf" {
		t.Errorf("attachment %+v", msg.Attachments)
	}
	if len(store.sent) != 1 || store.sent[0].Kind != KindInvoice || store.sent[0].SentBy != "ana@rivera.test" || store.sent[0].To != "carl@client.test" {
		t.Errorf("log %+v", store.sent)
	}
}

// A mail server that hangs uses up the send's whole time. The invoice must
// still not say it was emailed, and can be sent again at once (#1519).
func TestSendToAHungMailServerLeavesNoRecord(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		io.Copy(io.Discard, conn) // takes the connection and never says a word
	}()
	defer func(d time.Duration) { sendTimeout = d }(sendTimeout)
	sendTimeout = 200 * time.Millisecond

	mm, store, m := setup(date(2026, 12, 8), invoice(7, domain.InvoiceStatusUnpaid, date(2026, 12, 30), "carl@client.test"))
	mm.Mail = &mail.SMTPMailer{Addr: ln.Addr().String(), Host: "127.0.0.1", From: "no-reply@aumkeeper.com"}
	req := Request{WorkspaceID: 1, InvoiceID: 7, Business: "Rivera Coffee"}
	if _, err := mm.Send(context.Background(), req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung mail server: %v", err)
	}
	if len(store.sent) != 0 {
		t.Fatalf("the invoice still says it was emailed: %+v", store.sent)
	}
	mm.Mail = m
	if _, err := mm.Send(context.Background(), req); err != nil || len(m.sent) != 1 {
		t.Errorf("sending again: %v, %d emails", err, len(m.sent))
	}
}

func TestSendRefusals(t *testing.T) {
	today := date(2026, 12, 8)
	paid := invoice(2, domain.InvoiceStatusPaid, date(2026, 12, 1), "p@x.test")
	paid.AmountPaid = 120
	mm, _, m := setup(today,
		invoice(1, domain.InvoiceStatusUnpaid, date(2026, 12, 30), ""),
		paid,
		invoice(3, domain.InvoiceStatusVoid, date(2026, 12, 30), "v@x.test"),
	)
	for _, c := range []struct {
		name string
		req  Request
		want error
	}{
		{"no customer email", Request{WorkspaceID: 1, InvoiceID: 1}, ErrNoEmail},
		{"reminder for paid", Request{WorkspaceID: 1, InvoiceID: 2, Reminder: true}, ErrNotOpen},
		{"void", Request{WorkspaceID: 1, InvoiceID: 3}, ErrVoid},
		{"other workspace's invoice", Request{WorkspaceID: 2, InvoiceID: 1}, ErrNotFound},
		{"unknown invoice", Request{WorkspaceID: 1, InvoiceID: 99}, ErrNotFound},
		{"note too long", Request{WorkspaceID: 1, InvoiceID: 2, Message: strings.Repeat("a", MaxMessage+1)}, ErrMessageTooLong},
	} {
		if _, err := mm.Send(context.Background(), c.req); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if len(m.sent) != 0 {
		t.Fatalf("refusals sent %d emails", len(m.sent))
	}
	// A paid invoice can still be sent as a receipt.
	if _, err := mm.Send(context.Background(), Request{WorkspaceID: 1, InvoiceID: 2, Business: "B"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.sent[0].Body, "It's paid in full. Thank you!") {
		t.Errorf("paid wording:\n%s", m.sent[0].Body)
	}
}

func TestSendRateLimitAndMailOff(t *testing.T) {
	today := date(2026, 12, 8)
	mm, _, m := setup(today, invoice(1, domain.InvoiceStatusUnpaid, date(2026, 12, 30), "c@x.test"))
	mm.Limit = &countLimit{max: 1}
	req := Request{WorkspaceID: 1, InvoiceID: 1}
	if _, err := mm.Send(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := mm.Send(context.Background(), req); !errors.Is(err, ErrRateLimit) {
		t.Errorf("second send: %v, want rate limit", err)
	}
	mm.Mail = mail.Disabled{}
	if _, err := mm.Send(context.Background(), req); !errors.Is(err, ErrMailOff) || mm.Enabled() {
		t.Errorf("disabled mail: %v", err)
	}
	mm.Mail = &fakeMail{err: mail.ErrNotConfigured}
	if _, err := mm.Send(context.Background(), Request{WorkspaceID: 1, InvoiceID: 1}); err == nil {
		t.Error("send error must surface")
	}
	_ = m
}

func TestReminderWording(t *testing.T) {
	today := date(2026, 12, 8)
	overdue := invoice(4, domain.InvoiceStatusUnpaid, date(2026, 12, 1), "c@x.test")
	overdue.AmountPaid = 20
	msg := Compose(overdue, KindReminder, "Rivera Coffee", "", "", today)
	if msg.Subject != "Reminder: invoice INV-0004 is overdue" {
		t.Errorf("subject %q", msg.Subject)
	}
	for _, want := range []string{"was due on December 1, 2026 (7 days ago)", "The balance is $100.00", "If you've already paid"} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("missing %q:\n%s", want, msg.Body)
		}
	}
	if strings.Contains(msg.Body, "reply to this email") {
		t.Error("no reply-to: don't invite replies")
	}
	upcoming := Compose(invoice(5, domain.InvoiceStatusUnpaid, date(2026, 12, 30), "c@x.test"), KindReminder, "", "", "", today)
	if upcoming.Subject != "Reminder: invoice INV-0005 is due Dec 30" || !strings.Contains(upcoming.Body, "\nYour supplier\n") {
		t.Errorf("upcoming %q:\n%s", upcoming.Subject, upcoming.Body)
	}
	injected := Compose(invoice(6, domain.InvoiceStatusUnpaid, date(2026, 12, 30), "c@x.test"), KindInvoice, "Evil\r\nBcc: x@y", "", "", today)
	if strings.ContainsAny(injected.Subject+injected.FromName, "\r\n") {
		t.Errorf("business name must stay on one line: %q / %q", injected.Subject, injected.FromName)
	}
}

func TestAutoKindDue(t *testing.T) {
	due := date(2026, 12, 1)
	unpaid := invoice(1, domain.InvoiceStatusUnpaid, due, "c@x.test")
	for _, c := range []struct {
		today time.Time
		want  string
	}{
		{date(2026, 12, 1), ""},
		{date(2026, 12, 2), KindAuto1},
		{date(2026, 12, 7), KindAuto1},
		{date(2026, 12, 8), KindAuto7},
		{date(2026, 12, 31), KindAuto7},
		{date(2027, 1, 1), ""}, // more than 30 days late: don't start chasing
	} {
		if got := AutoKindDue(unpaid, c.today); got != c.want {
			t.Errorf("%s: %q, want %q", c.today.Format("Jan 2"), got, c.want)
		}
	}
	paid := invoice(2, domain.InvoiceStatusPaid, due, "c@x.test")
	if AutoKindDue(paid, date(2026, 12, 9)) != "" {
		t.Error("paid invoices get no reminders")
	}
}

func TestRunReminders(t *testing.T) {
	today := date(2026, 12, 8)
	mm, store, m := setup(today,
		invoice(1, domain.InvoiceStatusUnpaid, date(2026, 12, 6), "a@x.test"),  // 2 days late: auto 1
		invoice(2, domain.InvoiceStatusUnpaid, date(2026, 11, 30), "b@x.test"), // 8 days late: auto 7
		invoice(3, domain.InvoiceStatusUnpaid, date(2026, 12, 20), "c@x.test"), // not due yet
		invoice(4, domain.InvoiceStatusUnpaid, date(2026, 12, 6), ""),          // no email
	)
	n, err := mm.RunReminders(context.Background())
	if err != nil || n != 2 || len(m.sent) != 2 {
		t.Fatalf("run: %d %v", n, err)
	}
	if m.sent[0].ReplyTo != "owner@rivera.test" || !strings.Contains(m.sent[0].Subject, "INV-0001 is overdue") || m.sent[0].Attachments == nil {
		t.Errorf("auto reminder %+v", m.sent[0])
	}
	if n, _ := mm.RunReminders(context.Background()); n != 0 {
		t.Fatalf("second run sent %d; each reminder goes once", n)
	}
	if len(store.sent) != 0 {
		t.Error("automatic sends are logged by ClaimAuto, not Claim")
	}

	// A failed send is released and retried.
	mm2, store2, m2 := setup(today, invoice(1, domain.InvoiceStatusUnpaid, date(2026, 12, 6), "a@x.test"))
	m2.err = errors.New("smtp down")
	if n, _ := mm2.RunReminders(context.Background()); n != 0 || store2.released != 1 {
		t.Fatalf("failed: n %d released %d", n, store2.released)
	}
	m2.err = nil
	if n, _ := mm2.RunReminders(context.Background()); n != 1 {
		t.Fatalf("retry sent %d", n)
	}

	// One the mail server may have taken is not: the next hourly runs would
	// send the customer the same reminder again.
	mm3, store3, m3 := setup(today, invoice(1, domain.InvoiceStatusUnpaid, date(2026, 12, 6), "a@x.test"))
	m3.err = fmt.Errorf("smtp send: %w: %w", mail.ErrUnconfirmed, context.DeadlineExceeded)
	if n, _ := mm3.RunReminders(context.Background()); n != 0 || store3.released != 0 {
		t.Fatalf("unconfirmed: n %d released %d", n, store3.released)
	}
	m3.err = nil
	if n, _ := mm3.RunReminders(context.Background()); n != 0 {
		t.Fatalf("an unconfirmed reminder was sent again (%d)", n)
	}
}
