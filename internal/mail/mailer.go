// Package mail sends transactional email (sign-in links, catalogs).
package mail

import (
	"bytes"
	"context"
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
func FromEnv() Mailer {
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

	done := make(chan error, 1)
	go func() { done <- smtp.SendMail(s.Addr, auth, fromAddr, []string{m.To}, raw) }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("smtp send: %w", err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
