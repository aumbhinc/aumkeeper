// Package mail sends transactional email (sign-in links, catalogs).
package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"time"
)

// ErrNotConfigured is returned by a mailer that has nowhere to send mail.
var ErrNotConfigured = errors.New("email delivery is not configured")

// Category says why a customer is being contacted. An empty Category counts
// as Transactional, so existing senders are unchanged. Promotional messages
// to customers must go through consent.Gate (#812), which refuses them
// without recorded consent.
type Category string

const (
	// Transactional: order status, receipts, invoices, case replies.
	Transactional Category = "transactional"
	// Promotional: anything that offers, advertises or reminds to buy.
	Promotional Category = "promotional"
)

// Message is a plain-text email, optionally with attachments.
type Message struct {
	To      string
	Subject string
	Body    string

	// FromName, if set, replaces the sender's display name, e.g.
	// "Rivera Coffee via AumKeeper". The address stays the configured one.
	FromName string
	// ReplyTo, if set, is where replies go (e.g. the business's own email).
	ReplyTo string

	// Category is Transactional when empty.
	Category Category

	Attachments []Attachment
}

// Attachment is a file sent with a message.
type Attachment struct {
	Name        string // e.g. "catalog.pdf"
	ContentType string // e.g. "application/pdf"
	Data        []byte
}

type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// FromEnv picks a mailer from the environment:
//   - SMTP_HOST set: send through SMTP (SMTP_PORT, SMTP_USERNAME,
//     SMTP_PASSWORD, MAIL_FROM).
//   - otherwise, in development (APP_ENV=development): print the message
//     to the log, so sign-in links can be followed locally.
//   - otherwise: refuse to send, so links are never written to
//     production logs.
//   - on staging (APP_ENV=staging): only STAGING_MAIL_ALLOW recipients get
//     real email; the rest is logged and not sent (StagingMailer, #612).
//   - in development and staging, every message goes to DefaultDevInbox
//     (aumkeeper@gmail.com) instead of its real recipient (RedirectMailer).
//     MAIL_REDIRECT_TO picks another inbox, or "off" to turn it off.
func FromEnv() Mailer {
	target := redirectTarget()
	if os.Getenv("APP_ENV") == "staging" {
		allow := os.Getenv("STAGING_MAIL_ALLOW")
		if target != "" {
			allow += "," + target
		}
		return withRedirect(NewStagingMailer(fromEnv(), allow), target)
	}
	return withRedirect(fromEnv(), target)
}

func fromEnv() Mailer {
	if host := os.Getenv("SMTP_HOST"); host != "" {
		port := os.Getenv("SMTP_PORT")
		if port == "" {
			port = "587"
		}
		from := os.Getenv("MAIL_FROM")
		if from == "" {
			from = "AumKeeper <no-reply@aumkeeper.com>"
		}
		addr, err := netmail.ParseAddress(from)
		if err != nil || strings.ContainsAny(from, "\r\n") {
			return Disabled{}
		}
		addr.Name = "AumKeeper"
		from = addr.String()
		return &SMTPMailer{
			Addr:     net.JoinHostPort(host, port),
			Host:     host,
			Username: os.Getenv("SMTP_USERNAME"),
			Password: os.Getenv("SMTP_PASSWORD"),
			From:     from,
		}
	}
	if os.Getenv("APP_ENV") == "development" {
		return LogMailer{}
	}
	return Disabled{}
}

// LogMailer writes messages to the server log. Development only.
type LogMailer struct{}

func (LogMailer) Send(_ context.Context, m Message) error {
	log.Printf("📧 [dev mail] to=%s subject=%q reply-to=%q\n%s", m.To, m.Subject, m.ReplyTo, m.Body)
	for _, a := range m.Attachments {
		log.Printf("📎 [dev mail] attachment %s (%s, %d bytes)", a.Name, a.ContentType, len(a.Data))
	}
	return nil
}

// Disabled refuses every message.
type Disabled struct{}

func (Disabled) Send(context.Context, Message) error { return ErrNotConfigured }

// SMTPMailer sends through an SMTP relay with STARTTLS and PLAIN auth.
type SMTPMailer struct {
	Addr     string // host:port
	Host     string
	Username string
	Password string
	From     string // "Name <address>" or a bare address
}

func (s *SMTPMailer) Send(ctx context.Context, m Message) error {
	fromAddr := s.From
	if i := strings.LastIndex(fromAddr, "<"); i >= 0 {
		fromAddr = strings.TrimSuffix(fromAddr[i+1:], ">")
	}
	from := s.From
	if m.FromName != "" {
		from = (&netmail.Address{Name: m.FromName, Address: fromAddr}).String()
	}
	raw, err := Build(m, from, time.Now())
	if err != nil {
		return err
	}

	var auth smtp.Auth
	if s.Username != "" {
		auth = smtp.PlainAuth("", s.Username, s.Password, s.Host)
	}

	// Every send has a deadline, so a mail server that is down, blackholed
	// or stalls mid-conversation fails the send instead of leaving a
	// connection and goroutine stuck behind it.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultSendTimeout)
		defer cancel()
	}
	deadline, _ := ctx.Deadline()

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", s.Addr)
	if err != nil {
		return fmt.Errorf("smtp dial: %w", err)
	}
	defer conn.Close()
	conn.SetDeadline(deadline)
	// Cancelling ctx early unblocks any read or write in progress.
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if err := sendOn(conn, s.Host, auth, fromAddr, m.To, raw); err != nil {
		cause := err
		if ctx.Err() != nil {
			cause = ctx.Err()
		} else if errors.Is(err, os.ErrDeadlineExceeded) {
			// The connection deadline is ctx's deadline; it can fire a
			// moment before ctx itself reports it.
			cause = context.DeadlineExceeded
		}
		if errors.Is(err, ErrUnconfirmed) && cause != err {
			return fmt.Errorf("smtp send: %w: %w", ErrUnconfirmed, cause)
		}
		return fmt.Errorf("smtp send: %w", cause)
	}
	return nil
}

// ErrUnconfirmed is a send that broke off after the whole message was handed
// to the mail server and before it answered: the message may have been taken.
// Sending it again could deliver it twice, so a scheduled email keeps its
// claim (#1514). A refusal, or a failure before that point, is another error.
var ErrUnconfirmed = errors.New("the mail server did not confirm the message")

// DefaultSendTimeout bounds a send whose context has no deadline.
const DefaultSendTimeout = 30 * time.Second

// A scheduled email is claimed, sent and, if that fails, released, so that
// the next run tries it again. A deploy must not cut it off in between: the
// claim would stay and the email would never go out (#1514). The three steps
// together stay under the 15 seconds that shutdown waits for them (#1584).
const (
	// ClaimTimeout bounds taking or giving back one claim.
	ClaimTimeout = 2 * time.Second
	// ScheduledSendTimeout bounds composing and sending one scheduled email.
	ScheduledSendTimeout = 10 * time.Second
)

// Finish returns a context for one such step. It keeps ctx's values and goes
// on for up to d after ctx ends.
func Finish(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// sendOn runs one SMTP conversation on conn, as smtp.SendMail does:
// STARTTLS when offered, then AUTH when credentials are set.
func sendOn(conn net.Conn, host string, auth smtp.Auth, from, to string, raw []byte) error {
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		var refused *textproto.Error
		if errors.As(err, &refused) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrUnconfirmed, err)
	}
	// The server has the message now. How the goodbye goes changes nothing.
	c.Quit()
	return nil
}

// Build renders m as a MIME message from the given From header. Header
// values must not contain line breaks; non-ASCII text is encoded.
func Build(m Message, from string, now time.Time) ([]byte, error) {
	for _, v := range []string{m.To, m.Subject, m.ReplyTo, m.FromName, from} {
		if strings.ContainsAny(v, "\r\n") {
			return nil, errors.New("mail: header contains a line break")
		}
	}
	for _, a := range m.Attachments {
		if strings.ContainsAny(a.Name+a.ContentType, "\r\n\"") {
			return nil, errors.New("mail: bad attachment name or type")
		}
	}

	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", m.To)
	if m.ReplyTo != "" {
		fmt.Fprintf(&b, "Reply-To: %s\r\n", m.ReplyTo)
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", m.Subject))
	fmt.Fprintf(&b, "Date: %s\r\n", now.UTC().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")

	body := strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n", "\r\n")
	if len(m.Attachments) == 0 {
		b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
		b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		qp := quotedprintable.NewWriter(&b)
		qp.Write([]byte(body))
		qp.Close()
		return b.Bytes(), nil
	}

	mw := multipart.NewWriter(&b)
	fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", mw.Boundary())
	text, _ := mw.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/plain; charset=UTF-8"},
		"Content-Transfer-Encoding": {"quoted-printable"},
	})
	qp := quotedprintable.NewWriter(text)
	qp.Write([]byte(body))
	qp.Close()
	for _, a := range m.Attachments {
		part, _ := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {a.ContentType},
			"Content-Transfer-Encoding": {"base64"},
			"Content-Disposition":       {mime.FormatMediaType("attachment", map[string]string{"filename": a.Name})},
		})
		enc := base64.StdEncoding.EncodeToString(a.Data)
		for len(enc) > 76 {
			part.Write([]byte(enc[:76] + "\r\n"))
			enc = enc[76:]
		}
		part.Write([]byte(enc + "\r\n"))
	}
	mw.Close()
	return b.Bytes(), nil
}
