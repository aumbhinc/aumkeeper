// Package pickupmail delivers the emails recorded for online pickup orders
// (#529), and the owner's alerts about new quote requests (#1311), which
// use the same queue. Each email is written from the order's state when it
// is sent, so a "ready" email for an order cancelled in the meantime is dropped.
// Temporary failures are retried with backoff; an email whose outcome is
// unknown is never sent again automatically, and staff see it instead.
package pickupmail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/textproto"
	"os"
	"strings"
	"time"
	"unicode"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupexpiry"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgconn"
)

// SendTimeout bounds one email, so a slow mail server can't hold a
// shopper's confirmation page for long.
const SendTimeout = 5 * time.Second

// Classify turns a send error into an outcome. Only failures where the
// message certainly wasn't taken are retried.
func Classify(err error) repository.PickupMailOutcome {
	if err == nil {
		return repository.PickupMailOutcome{Status: repository.PickupMailAccepted}
	}
	if errors.Is(err, mail.ErrNotConfigured) {
		return repository.PickupMailOutcome{Status: repository.PickupMailFailed, Reason: "not configured"}
	}
	var reply *textproto.Error
	if errors.As(err, &reply) {
		if reply.Code >= 500 {
			return repository.PickupMailOutcome{Status: repository.PickupMailFailed, Reason: "rejected"}
		}
		if reply.Code >= 400 {
			return repository.PickupMailOutcome{Status: repository.PickupMailPending, Reason: "deferred"}
		}
	}
	var op *net.OpError
	if (errors.As(err, &op) && op.Op == "dial") || strings.HasPrefix(err.Error(), "smtp dial:") {
		return repository.PickupMailOutcome{Status: repository.PickupMailPending, Reason: "unreachable"}
	}
	// A timeout or dropped connection mid-conversation: the provider may
	// have taken it. Sending again could send it twice.
	return repository.PickupMailOutcome{Status: repository.PickupMailFailed, Reason: "unconfirmed"}
}

// plain makes a value typed by a shopper safe for a plain-text email: every
// control character, line breaks included, becomes a space, so it can't
// start a line of its own. Rows stored before checkout refused such
// characters may still hold them.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// Compose writes the email, or reports that it no longer applies. statusURL
// is the customer's private order link, known only to the request that
// created it; later attempts point to the link recovery page instead.
func Compose(m repository.PickupMail, baseURL, statusURL string) (mail.Message, bool) {
	code := domain.Order{Number: m.Number}.Code()
	base := strings.TrimRight(baseURL, "/")
	cancelled := m.OrderStatus == domain.OrderStatusCancelled
	money := currency.For(m.Currency).Plain
	var lines strings.Builder
	for _, it := range m.Lines {
		fmt.Fprintf(&lines, "%d × %s: %s\n", it.Quantity, it.Name, money(it.TotalCents))
	}
	if m.TaxName != "" && !m.TaxIncluded {
		fmt.Fprintf(&lines, "%s: %s\n", m.TaxName, money(m.TaxCents))
	}
	fmt.Fprintf(&lines, "Total due: %s\n", money(m.TotalCents))
	if m.TaxIncluded && m.TaxCents > 0 {
		fmt.Fprintf(&lines, "Includes %s: %s\n", currency.InlineTaxName(m.TaxName), money(m.TaxCents))
	}
	from := m.StoreName + " via AumKeeper"
	track := ""
	switch {
	case statusURL != "":
		track = "\nCheck your order any time (keep this link private):\n" + statusURL + "\n"
	case base != "" && m.Slug != "":
		track = "\nCheck your order: " + base + "/shop/" + m.Slug + "/order (enter your order number and this email address).\n"
	}
	pickup := ""
	if d := m.Pickup; d != nil {
		if d.Address != "" {
			pickup += "\nPickup address: " + d.Address + "\n"
		}
		if d.Instructions != "" {
			pickup += "Arrival instructions: " + d.Instructions + "\n"
		}
	}
	contact := ""
	if m.StoreReplyTo != "" {
		contact = "\nQuestions? Reply to this email.\n"
	}
	// What the store's own rules mean for this order (#1556). With automatic
	// cancelling off nothing keeps a deadline, so none is stated.
	if !pickupexpiry.Enabled(os.Getenv) {
		m.AcceptBy, m.CollectBy = "", ""
	}
	acceptBy, collectBy := "", ""
	if m.AcceptBy != "" {
		acceptBy = "If the store has not accepted it by " + m.AcceptBy + ", it is cancelled and you pay nothing.\n"
	}
	if m.PolicyNote != "" {
		acceptBy += "\nChanges and cancellations: " + m.PolicyNote + "\n"
	}
	if m.CollectBy != "" {
		collectBy = "Please collect it by " + m.CollectBy + ". After that the order is cancelled.\n"
	}

	switch m.Event {
	case repository.PickupEventQuoteReceived:
		// Only the verified owner sign-in email, looked up at send time.
		if m.Recipient == "" {
			return mail.Message{}, false
		}
		return ComposeQuoteAlert(m.Recipient, base), true
	case repository.PickupEventStoreReceived:
		// No verified owner email: send nothing rather than guess (#1281).
		if cancelled || m.Recipient == "" {
			return mail.Message{}, false
		}
		return mail.Message{
			To:      m.Recipient,
			Subject: "New pickup order " + code,
			ReplyTo: m.CheckoutEmail,
			Body: fmt.Sprintf("New online pickup order %s, payment due when the order is ready.\n\nCustomer: %s\nEmail: %s\nPhone: %s\n%s\n%s\nSee it: %s/orders?id=%d\n",
				code, plain(m.CustomerName), plain(m.CheckoutEmail), plain(m.CustomerPhone), customerNoteLine(m.Notes), lines.String(), base, m.OrderID),
		}, true
	case repository.PickupEventReceived:
		if cancelled {
			return mail.Message{}, false
		}
		// Anyone can type any address into checkout, so this carries
		// nothing else the visitor typed.
		return mail.Message{
			To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
			Subject: "Your pickup order " + code,
			Body: fmt.Sprintf("%s received your order %s.\n\n%s\nPay when your order is ready. The store will let you know.\n%s%s%s%s",
				m.StoreName, code, lines.String(), acceptBy, pickup, track, contact),
		}, true
	case repository.PickupEventReady:
		if m.OrderStatus != domain.OrderStatusOpen || m.Stage != "ready" {
			return mail.Message{}, false
		}
		return mail.Message{
			To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
			Subject: "Pickup ready: " + code,
			Body:    fmt.Sprintf("Your order %s is ready to collect from %s. Bring your order number when you pick up.\n%s%s%s", code, m.StoreName, collectBy, pickup, contact),
		}, true
	case repository.PickupEventCollectReminder:
		if m.OrderStatus != domain.OrderStatusOpen || m.Stage != "ready" || m.CollectBy == "" {
			return mail.Message{}, false
		}
		return mail.Message{
			To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
			Subject: "Still waiting for you: pickup order " + code,
			Body:    fmt.Sprintf("Your order %s is ready at %s and hasn't been collected yet.\n%s%s%s%s", code, m.StoreName, collectBy, pickup, track, contact),
		}, true
	case repository.PickupEventCancelled:
		if !cancelled {
			return mail.Message{}, false
		}
		if m.Uncollected {
			return mail.Message{
				To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
				Subject: "Pickup order cancelled: " + code,
				Body:    fmt.Sprintf("Your order %s was ready at %s but was not collected in time, so it was cancelled. You have not been charged for it. You are welcome to order again.\n%s", code, m.StoreName, contact),
			}, true
		}
		if m.Expired {
			return mail.Message{
				To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
				Subject: "Pickup order cancelled: " + code,
				Body:    fmt.Sprintf("%s did not confirm your pickup order %s in time, so it was cancelled. You have not been charged for it. You are welcome to order again.\n%s", m.StoreName, code, contact),
			}, true
		}
		return mail.Message{
			To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
			Subject: "Pickup order cancelled: " + code,
			Body:    fmt.Sprintf("%s cancelled your pickup order %s. You have not been charged for it.\n%s", m.StoreName, code, contact),
		}, true
	case repository.PickupEventCollected:
		if m.OrderStatus != domain.OrderStatusFulfilled {
			return mail.Message{}, false
		}
		return mail.Message{
			To: m.Recipient, FromName: from, ReplyTo: m.StoreReplyTo,
			Subject: "Thanks for picking up " + code,
			Body:    fmt.Sprintf("You collected order %s from %s. Thank you!\n%s", code, m.StoreName, contact),
		}, true
	}
	return mail.Message{}, false
}

// ComposeQuoteAlert is the owner's email about a new quote request (privacy
// hold on #1221): a fixed subject and a link to the signed-in inbox, with no
// customer name, contact details, message or Reply-To. The owner replies
// from the inbox, which shows how the customer asked to be reached.
func ComposeQuoteAlert(to, baseURL string) mail.Message {
	body := "A customer sent a quote request through your online store.\n\n" +
		"Sign in to read it and reply:\n" + strings.TrimRight(baseURL, "/") + "/online-store/inquiries\n\n" +
		"Nothing was ordered or charged.\n"
	return mail.Message{To: to, Subject: "New quote request", Body: body}
}

// subject names what an email is about in logs: ids only.
func subject(m repository.PickupMail) string {
	if m.Event == repository.PickupEventQuoteReceived {
		return fmt.Sprintf("quote request %d", m.InquiryID)
	}
	return fmt.Sprintf("pickup order %d", m.OrderID)
}

// errKind describes an error for a log line without its text, which could
// carry an address or other data: its type, plus the SQLSTATE for a
// database error.
func errKind(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &pg):
		return "database error " + pg.Code
	}
	return fmt.Sprintf("%T", err)
}

// Deliver sends one claimed email and records the outcome.
func Deliver(ctx context.Context, db repository.CommerceDB, mailer mail.Mailer, baseURL string, m repository.PickupMail, statusURL string, now func() time.Time) repository.PickupMailOutcome {
	ctx = context.WithoutCancel(ctx)
	msg, ok := Compose(m, baseURL, statusURL)
	msg.Category = mail.Transactional // order status is never promotional
	out := repository.PickupMailOutcome{Status: repository.PickupMailSuppressed, Reason: "no longer applies"}
	if ok {
		if mailer == nil {
			out = Classify(mail.ErrNotConfigured)
		} else {
			sendCtx, cancel := context.WithTimeout(ctx, SendTimeout)
			out = Classify(mailer.Send(sendCtx, msg))
			cancel()
		}
	}
	if out.Status != repository.PickupMailAccepted && out.Status != repository.PickupMailSuppressed {
		// Never log the address or the message: only what and why.
		log.Printf("%s: %s email %s (%s, attempt %d)", subject(m), m.Event, out.Status, out.Reason, m.Attempts)
	}
	saveCtx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()
	if err := repository.FinishPickupMail(saveCtx, db, m, out, now()); err != nil {
		log.Printf("%s: could not record %s email outcome (%s)", subject(m), m.Event, errKind(err))
	}
	return out
}

// DeliverNow sends an order's queued email for event right away, for the
// request that queued it. ok is false when there was nothing to send (it
// was already taken, sent or dropped).
func DeliverNow(ctx context.Context, db repository.CommerceDB, mailer mail.Mailer, baseURL string, workspaceID, orderID int, event, statusURL string) (repository.PickupMailOutcome, bool) {
	claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SendTimeout)
	m, err := repository.ClaimPickupMail(claimCtx, db, workspaceID, orderID, event, time.Now())
	cancel()
	if err != nil {
		if !errors.Is(err, repository.ErrNotFound) {
			log.Printf("pickup order %d: claim %s email: %v", orderID, event, err)
		}
		return repository.PickupMailOutcome{}, false
	}
	return Deliver(ctx, db, mailer, baseURL, m, statusURL, time.Now), true
}

// DeliverQuoteAlertNow makes the first attempt at a new quote request's
// owner alert, for the request that queued it. A failed attempt stays
// queued and the Sender retries it; one interrupted mid-send is never sent
// again automatically. ok is false when there was nothing to send.
func DeliverQuoteAlertNow(ctx context.Context, db repository.CommerceDB, mailer mail.Mailer, baseURL string, workspaceID int, inquiryID int64) (repository.PickupMailOutcome, bool) {
	claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SendTimeout)
	m, err := repository.ClaimQuoteAlert(claimCtx, db, workspaceID, inquiryID, time.Now())
	cancel()
	if err != nil {
		if !errors.Is(err, repository.ErrNotFound) {
			// The reason, never the address or the request.
			log.Printf("quote request %d: claim owner alert failed workspace=%d (%s)", inquiryID, workspaceID, errKind(err))
		}
		return repository.PickupMailOutcome{}, false
	}
	return Deliver(ctx, db, mailer, baseURL, m, "", time.Now), true
}

// Sender retries queued pickup emails and quote request alerts. Every
// machine may run one.
type Sender struct {
	DB      repository.CommerceDB
	Mail    mail.Mailer
	BaseURL string
	Batch   int
	Now     func() time.Time
}

func (s *Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// RunOnce marks abandoned sends as unconfirmed, then sends what is due.
// It returns how many emails were accepted.
func (s *Sender) RunOnce(ctx context.Context) (int, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	if n, err := repository.ExpirePickupMailLeases(ctx, s.DB, s.now()); err != nil {
		return 0, fmt.Errorf("expire pickup email leases: %w", err)
	} else if n > 0 {
		log.Printf("⚠️ %d pickup email(s) were interrupted mid-send; staff can resend them", n)
	}
	batch := s.Batch
	if batch <= 0 {
		batch = 25
	}
	// One email is claimed at a time. A claimed email whose sender stops (a
	// deploy, a crash) is never sent again, so claiming a whole batch would
	// lose the ones not started yet. Once ctx ends nothing more is claimed.
	accepted := 0
	for i := 0; i < batch && ctx.Err() == nil; i++ {
		claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SendTimeout)
		due, err := repository.ClaimDuePickupMail(claimCtx, s.DB, s.now(), 1)
		cancel()
		if err != nil {
			return accepted, err
		}
		if len(due) == 0 {
			break
		}
		if Deliver(ctx, s.DB, s.Mail, s.BaseURL, due[0], "", s.now).Status == repository.PickupMailAccepted {
			accepted++
		}
	}
	return accepted, nil
}

// Run calls RunOnce after first, then every interval, until ctx ends.
func (s *Sender) Run(ctx context.Context, first, interval time.Duration) {
	if _, disabled := s.Mail.(mail.Disabled); s.Mail == nil || disabled {
		log.Println("⚠️ Pickup emails are queued but not sent: set SMTP_HOST")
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
		runCtx, cancel := context.WithTimeout(ctx, time.Minute)
		if _, err := s.RunOnce(runCtx); err != nil {
			log.Printf("❌ pickup emails: %v", err)
		}
		cancel()
		timer.Reset(interval)
	}
}

// customerNoteLine is the "Note from the customer" line for the store's
// email, or "" when the customer left none (#1302). Only the store's email
// carries it: the customer's own confirmation repeats nothing a visitor typed.
func customerNoteLine(notes string) string {
	if note := domain.CustomerNote(notes); note != "" {
		return "Note from the customer: " + plain(note) + "\n"
	}
	return ""
}
