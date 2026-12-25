// Package invoicemail emails invoices to customers (#64): on demand from
// the invoice page, and, for businesses that turn it on, automatic
// reminders once an invoice is overdue. Each send attaches the invoice PDF
// and is logged, so the invoice shows when it was emailed.
package invoicemail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

// Kinds of invoice email, as logged.
const (
	KindInvoice  = "invoice"  // sent by hand: here's your invoice
	KindReminder = "reminder" // sent by hand: a nudge to pay
	KindAuto1    = "auto_overdue_1"
	KindAuto7    = "auto_overdue_7"
)

// Automatic reminders go out once an invoice is this many days overdue.
var autoSchedule = []struct {
	Days int
	Kind string
}{{1, KindAuto1}, {7, KindAuto7}}

// RepeatWindow is how long the same manual email for an invoice counts as a
// double tap or a retry, and isn't sent again (#1519).
const RepeatWindow = time.Minute

// sendTimeout bounds claiming and sending one manual email. Tests shorten it.
var sendTimeout = mail.DefaultSendTimeout + 10*time.Second

// MaxMessage is the longest personal note allowed on a manual send.
const MaxMessage = 1000

var (
	// ErrNoEmail: the customer has no email address on file.
	ErrNoEmail = errors.New("this customer has no email address; add one on their customer page first")
	// ErrNotOpen: only unpaid invoices get reminders.
	ErrNotOpen = errors.New("only unpaid invoices can get a payment reminder")
	// ErrVoid: void invoices aren't sent.
	ErrVoid = errors.New("void invoices can't be emailed")
	// ErrMailOff: the server has no way to send email.
	ErrMailOff = errors.New("email is not set up on this server")
	// ErrRateLimit: too many invoice emails from one business in an hour.
	ErrRateLimit = errors.New("too many invoice emails in the last hour; please try again later")
	// ErrMessageTooLong: the personal note is over MaxMessage characters.
	ErrMessageTooLong = fmt.Errorf("keep the note under %d characters", MaxMessage)
	// ErrJustSent: the same email went out, or began to, within RepeatWindow.
	ErrJustSent = errors.New("this email was just sent")
	// ErrNotFound: no such invoice in the workspace.
	ErrNotFound = errors.New("invoice not found")
)

// Sent is one logged invoice email.
type Sent struct {
	WorkspaceID int
	InvoiceID   int
	Kind        string
	To          string
	SentBy      string // email of who sent it; "" for automatic reminders
	SentAt      time.Time
}

// Workspace is a business that has automatic reminders on.
type Workspace struct {
	ID      int
	Name    string
	ReplyTo string // the owner's email, so customers' replies reach them
	// TimeZone is the business's own zone, "" when it hasn't set one.
	TimeZone string
}

// Store logs sends and keeps automatic reminders to once each.
type Store interface {
	// Claim logs a manual email before it's sent. ok is false when the same
	// kind was logged for the invoice and address within RepeatWindow.
	Claim(ctx context.Context, s Sent) (id int64, ok bool, err error)
	// Release forgets a claim whose send failed, so it can be sent again.
	Release(ctx context.Context, workspaceID int, id int64) error
	// ClaimAuto records an automatic reminder before it's sent; false if
	// it was already sent (by this or another machine).
	ClaimAuto(ctx context.Context, workspaceID, invoiceID int, kind, to string) (bool, error)
	// ReleaseAuto forgets a claim whose send failed, so it's retried.
	ReleaseAuto(ctx context.Context, workspaceID, invoiceID int, kind string) error
	// ReminderWorkspaces lists businesses with automatic reminders on.
	ReminderWorkspaces(ctx context.Context) ([]Workspace, error)
}

// Invoices reads a workspace's invoices and renders one as a PDF.
type Invoices interface {
	ListInvoices(ctx context.Context, workspaceID int, include ...int) ([]domain.Invoice, error)
	PDF(ctx context.Context, workspaceID, invoiceID int, business string) (fileName string, data []byte, err error)
}

// Limiter caps manual sends per business (handlers.RateLimiter).
type Limiter interface{ Allow(key string) bool }

// Mailer sends invoice emails.
type Mailer struct {
	Store    Store
	Invoices Invoices
	Mail     mail.Mailer
	Limit    Limiter
	Loc      *time.Location
	Now      func() time.Time
}

// Enabled reports whether invoices can be emailed at all.
func (m *Mailer) Enabled() bool {
	if m == nil || m.Mail == nil || m.Store == nil || m.Invoices == nil {
		return false
	}
	_, off := m.Mail.(mail.Disabled)
	return !off
}

// Request is a manual send from the invoice page.
type Request struct {
	WorkspaceID int
	InvoiceID   int
	Business    string // shown as the sender and on the PDF
	Reminder    bool   // a payment reminder instead of the first send
	Message     string // optional personal note
	SentBy      string // the signed-in user's email; replies go here
}

// Send emails one invoice to its customer now and returns the address it
// went to.
func (m *Mailer) Send(ctx context.Context, req Request) (string, error) {
	if !m.Enabled() {
		return "", ErrMailOff
	}
	note := strings.TrimSpace(req.Message)
	if utf8.RuneCountInString(note) > MaxMessage {
		return "", ErrMessageTooLong
	}
	inv, err := m.find(ctx, req.WorkspaceID, req.InvoiceID)
	if err != nil {
		return "", err
	}
	kind := KindInvoice
	if req.Reminder {
		kind = KindReminder
	}
	if err := sendable(inv, kind); err != nil {
		return "", err
	}
	if m.Limit != nil && !m.Limit.Allow(fmt.Sprintf("ws%d", req.WorkspaceID)) {
		return "", ErrRateLimit
	}
	msg, err := m.message(ctx, inv, kind, req.Business, note, req.SentBy)
	if err != nil {
		return "", err
	}
	// From here the email and its record finish together, even if the
	// browser has gone: otherwise the page says "Not emailed yet" about an
	// invoice the customer has, and the owner sends it twice.
	ctx, cancel := mail.Finish(ctx, sendTimeout)
	defer cancel()
	id, ok, err := m.Store.Claim(ctx, Sent{WorkspaceID: req.WorkspaceID, InvoiceID: inv.ID, Kind: kind,
		To: msg.To, SentBy: req.SentBy, SentAt: m.now()})
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrJustSent
	}
	if err := m.Mail.Send(ctx, msg); err != nil {
		// A mail server that hangs uses up ctx, so this has its own time.
		releaseCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
		defer cancel()
		if rerr := m.Store.Release(releaseCtx, req.WorkspaceID, id); rerr != nil {
			log.Printf("❌ release invoice email %d: %v", inv.ID, rerr)
		}
		if errors.Is(err, mail.ErrNotConfigured) {
			return "", ErrMailOff
		}
		return "", err
	}
	return msg.To, nil
}

// RunReminders sends every automatic reminder that is due and returns how
// many went out.
func (m *Mailer) RunReminders(ctx context.Context) (int, error) {
	if !m.Enabled() {
		return 0, nil
	}
	spaces, err := m.Store.ReminderWorkspaces(ctx)
	if err != nil {
		return 0, fmt.Errorf("reminder workspaces: %w", err)
	}
	sent := 0
	for _, ws := range spaces {
		if ctx.Err() != nil {
			break // stopping: the next run takes the rest
		}
		// Due dates are the business's calendar days, not the server's (#1515).
		ctx := config.WithBusinessLocation(ctx, ws.TimeZone)
		today := m.today(ctx)
		invoices, err := m.Invoices.ListInvoices(ctx, ws.ID)
		if err != nil {
			log.Printf("❌ reminders for workspace %d: %v", ws.ID, err)
			continue
		}
		for _, inv := range invoices {
			// Once ctx ends nothing more is claimed, and the reminder
			// already claimed is still sent or released (#1514).
			if ctx.Err() != nil {
				break
			}
			kind := AutoKindDue(inv, today)
			if kind == "" || sendable(inv, kind) != nil {
				continue
			}
			claimCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
			ok, err := m.Store.ClaimAuto(claimCtx, ws.ID, inv.ID, kind, inv.Customer.Email)
			cancel()
			if err != nil {
				return sent, fmt.Errorf("claim reminder: %w", err)
			}
			if !ok {
				continue
			}
			sendCtx, cancel := mail.Finish(ctx, mail.ScheduledSendTimeout)
			msg, err := m.message(sendCtx, inv, kind, ws.Name, "", ws.ReplyTo)
			if err == nil {
				err = m.Mail.Send(sendCtx, msg)
			}
			cancel()
			if err != nil {
				log.Printf("❌ %s for invoice %d: %v", kind, inv.ID, err)
				if errors.Is(err, mail.ErrUnconfirmed) {
					continue // it may have gone out: never send it twice
				}
				releaseCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
				rerr := m.Store.ReleaseAuto(releaseCtx, ws.ID, inv.ID, kind)
				cancel()
				if rerr != nil {
					log.Printf("❌ release %s for invoice %d: %v", kind, inv.ID, rerr)
				}
				continue
			}
			sent++
		}
	}
	return sent, nil
}

// Run calls RunReminders after first, then every interval, until ctx ends.
func (m *Mailer) Run(ctx context.Context, first, interval time.Duration) {
	if !m.Enabled() {
		log.Println("⚠️ Automatic invoice reminders are off: set SMTP_HOST")
		return
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if n, err := m.RunReminders(runCtx); err != nil {
			log.Printf("❌ invoice reminders: %v", err)
		} else if n > 0 {
			log.Printf("📧 sent %d invoice reminders", n)
		}
		cancel()
		timer.Reset(interval)
	}
}

// AutoKindDue is the automatic reminder an invoice is due on today (a
// date-only value), or "". Only the latest step counts: an invoice first
// seen at 9 days overdue gets the 7-day reminder, not both.
func AutoKindDue(inv domain.Invoice, today time.Time) string {
	if inv.Status != domain.InvoiceStatusUnpaid || inv.Balance() <= 0 {
		return ""
	}
	overdue := int(today.Sub(inv.DueDate).Hours() / 24)
	kind := ""
	for _, s := range autoSchedule {
		if overdue >= s.Days {
			kind = s.Kind
		}
	}
	// Don't start chasing invoices that went overdue long before
	// reminders were turned on.
	if overdue > 30 {
		return ""
	}
	return kind
}

func sendable(inv domain.Invoice, kind string) error {
	if inv.Status == domain.InvoiceStatusVoid {
		return ErrVoid
	}
	if kind != KindInvoice && (inv.Status != domain.InvoiceStatusUnpaid || inv.Balance() <= 0) {
		return ErrNotOpen
	}
	if strings.TrimSpace(inv.Customer.Email) == "" {
		return ErrNoEmail
	}
	return nil
}

func (m *Mailer) find(ctx context.Context, workspaceID, invoiceID int) (domain.Invoice, error) {
	invoices, err := m.Invoices.ListInvoices(ctx, workspaceID, invoiceID)
	if err != nil {
		return domain.Invoice{}, err
	}
	for _, inv := range invoices {
		if inv.ID == invoiceID {
			return inv, nil
		}
	}
	return domain.Invoice{}, ErrNotFound
}

// message builds the email with the PDF attached.
func (m *Mailer) message(ctx context.Context, inv domain.Invoice, kind, business, note, replyTo string) (mail.Message, error) {
	name, data, err := m.Invoices.PDF(ctx, inv.WorkspaceID, inv.ID, business)
	if err != nil {
		return mail.Message{}, fmt.Errorf("invoice PDF: %w", err)
	}
	msg := Compose(inv, kind, business, note, replyTo, m.today(ctx))
	msg.Category = mail.Transactional // invoices are never promotional
	msg.Attachments = []mail.Attachment{{Name: name, ContentType: "application/pdf", Data: data}}
	return msg, nil
}

// Compose writes the email text for inv. today is a date-only value.
func Compose(inv domain.Invoice, kind, business, note, replyTo string, today time.Time) mail.Message {
	business = oneLine(business, 80)
	sender := business
	if sender == "" {
		sender = "Your supplier"
	}
	greeting := "Hello"
	if f := oneLine(inv.Customer.FirstName, 40); f != "" {
		greeting = "Hi " + f
	}
	money := currency.For(inv.Currency).Format
	code := inv.Code()
	due := inv.DueDate.Format("January 2, 2006")
	balance := money(inv.Balance())

	var subject string
	var b strings.Builder
	fmt.Fprintf(&b, "%s,\n\n", greeting)
	if note != "" {
		b.WriteString(note + "\n\n")
	}
	switch kind {
	case KindInvoice:
		subject = fmt.Sprintf("Invoice %s from %s", code, sender)
		switch {
		case inv.Status == domain.InvoiceStatusPaid:
			fmt.Fprintf(&b, "Attached is invoice %s for %s. It's paid in full. Thank you!\n", code, money(inv.Amount))
		case inv.PartlyPaid():
			fmt.Fprintf(&b, "Attached is invoice %s for %s. %s has been paid, leaving %s due by %s.\n", code, money(inv.Amount), money(inv.AmountPaid), balance, due)
		default:
			fmt.Fprintf(&b, "Attached is invoice %s for %s, due by %s.\n", code, money(inv.Amount), due)
		}
		if inv.Order.TaxInclusive && inv.Order.Tax > 0 {
			fmt.Fprintf(&b, "The total includes %s of %s.\n", currency.InlineTaxName(inv.Order.TaxName), money(inv.Order.Tax))
		}
	default: // reminders
		if inv.Overdue(today) {
			days := int(today.Sub(inv.DueDate).Hours() / 24)
			subject = fmt.Sprintf("Reminder: invoice %s is overdue", code)
			fmt.Fprintf(&b, "This is a friendly reminder that invoice %s was due on %s (%s ago). The balance is %s.\n", code, due, dayCount(days), balance)
		} else {
			subject = fmt.Sprintf("Reminder: invoice %s is due %s", code, inv.DueDate.Format("Jan 2"))
			fmt.Fprintf(&b, "This is a friendly reminder that invoice %s is due on %s. The balance is %s.\n", code, due, balance)
		}
		b.WriteString("A copy is attached. If you've already paid, thank you, and please ignore this note.\n")
	}
	if replyTo != "" {
		b.WriteString("\nQuestions about this invoice? Just reply to this email.\n")
	}
	fmt.Fprintf(&b, "\n%s\n", sender)
	return mail.Message{
		To:       strings.TrimSpace(inv.Customer.Email),
		Subject:  subject,
		Body:     b.String(),
		FromName: sender + " via AumKeeper",
		ReplyTo:  replyTo,
	}
}

func (m *Mailer) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// today is the current date in the business time zone carried by ctx, or in
// m.Loc without one, as a date-only value (midnight UTC), like invoice dates.
func (m *Mailer) today(ctx context.Context) time.Time {
	return config.BusinessDate(m.now(), config.BusinessLocation(ctx, m.Loc))
}

func dayCount(n int) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

// oneLine keeps s to one line of at most n characters, so a name can't
// inject headers or run on.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}
