// Package mail sends transactional email (sign-in links).
package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/smtp"
	"os"
	"strings"
	"time"
)

// ErrNotConfigured is returned by a mailer that has nowhere to send mail.
var ErrNotConfigured = errors.New("email delivery is not configured")

// Message is a plain-text email.
type Message struct {
	To      string
	Subject string
	Body    string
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
	log.Printf("📧 [dev mail] to=%s subject=%q\n%s", m.To, m.Subject, m.Body)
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
	if strings.ContainsAny(m.To+m.Subject, "\r\n") {
		return errors.New("mail: header contains a line break")
	}
	fromAddr := s.From
	if i := strings.LastIndex(fromAddr, "<"); i >= 0 {
		fromAddr = strings.TrimSuffix(fromAddr[i+1:], ">")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", s.From)
	fmt.Fprintf(&b, "To: %s\r\n", m.To)
	fmt.Fprintf(&b, "Subject: %s\r\n", m.Subject)
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().UTC().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
	b.WriteString(strings.ReplaceAll(m.Body, "\n", "\r\n"))

	var auth smtp.Auth
	if s.Username != "" {
		auth = smtp.PlainAuth("", s.Username, s.Password, s.Host)
	}

	done := make(chan error, 1)
	go func() { done <- smtp.SendMail(s.Addr, auth, fromAddr, []string{m.To}, []byte(b.String())) }()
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
