package mail

import (
	netmail "net/mail"
	"testing"
)

func TestConfiguredSenderIdentity(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.com")
	for _, from := range []string{"", "sender@example.com", "Old Name <sender@example.com>"} {
		t.Setenv("MAIL_FROM", from)
		s, ok := FromEnv().(*SMTPMailer)
		if !ok {
			t.Fatal("expected SMTP mailer")
		}
		a, err := netmail.ParseAddress(s.From)
		if err != nil || a.Name != "AumKeeper" {
			t.Fatalf("sender = %q, err = %v", s.From, err)
		}
	}
	t.Setenv("MAIL_FROM", "invalid address")
	if _, ok := FromEnv().(Disabled); !ok {
		t.Fatal("invalid sender must disable delivery")
	}
}
