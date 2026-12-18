package mail

import (
	"context"
	"strings"
	"testing"
	"time"
)

type capture struct{ got []Message }

func (c *capture) Send(_ context.Context, m Message) error {
	c.got = append(c.got, m)
	return nil
}

func TestRedirectMailerRewritesRecipient(t *testing.T) {
	c := &capture{}
	r := &RedirectMailer{Next: c, To: DefaultDevInbox}
	err := r.Send(context.Background(), Message{To: "customer@example.com", Subject: "Your order", Body: "Hi", ReplyTo: "shop@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	m := c.got[0]
	if m.To != "aumkeeper@gmail.com" || m.ReplyTo != "" {
		t.Fatalf("to=%q reply-to=%q", m.To, m.ReplyTo)
	}
	if !strings.Contains(m.Subject, "customer@example.com") || !strings.HasSuffix(m.Subject, "Your order") {
		t.Fatalf("subject %q", m.Subject)
	}
	if !strings.Contains(m.Body, "Original recipient: customer@example.com") || !strings.HasSuffix(m.Body, "Hi") {
		t.Fatalf("body %q", m.Body)
	}
	if _, err := Build(m, "AumKeeper <no-reply@aumkeeper.com>", time.Now()); err != nil {
		t.Fatalf("redirected message must still build: %v", err)
	}
}

func TestFromEnvRedirectsDevAndStaging(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.test")
	t.Setenv("MAIL_FROM", "")
	t.Setenv("MAIL_REDIRECT_TO", "")
	t.Setenv("STAGING_MAIL_ALLOW", "")

	for _, env := range []string{"development", "staging"} {
		t.Setenv("APP_ENV", env)
		r, ok := FromEnv().(*RedirectMailer)
		if !ok || r.To != DefaultDevInbox {
			t.Fatalf("%s: got %T %+v", env, FromEnv(), r)
		}
	}

	// Staging delivers the redirected mail: the dev inbox is allowed.
	t.Setenv("APP_ENV", "staging")
	r := FromEnv().(*RedirectMailer)
	s, ok := r.Next.(*StagingMailer)
	if !ok || !s.Allowed(DefaultDevInbox) || s.Allowed("customer@example.com") {
		t.Fatalf("staging next: %T %+v", r.Next, s)
	}

	// Production sends to real recipients unless told otherwise.
	t.Setenv("APP_ENV", "")
	if _, ok := FromEnv().(*SMTPMailer); !ok {
		t.Fatalf("production: got %T", FromEnv())
	}
	t.Setenv("MAIL_REDIRECT_TO", "qa@example.test")
	if r, ok := FromEnv().(*RedirectMailer); !ok || r.To != "qa@example.test" {
		t.Fatalf("explicit redirect: got %T", FromEnv())
	}

	// "off" turns the redirect off in development.
	t.Setenv("APP_ENV", "development")
	t.Setenv("MAIL_REDIRECT_TO", "off")
	if _, ok := FromEnv().(*SMTPMailer); !ok {
		t.Fatalf("off: got %T", FromEnv())
	}

	// Email that is off stays visibly off.
	t.Setenv("APP_ENV", "")
	t.Setenv("SMTP_HOST", "")
	t.Setenv("MAIL_REDIRECT_TO", "qa@example.test")
	if _, ok := FromEnv().(Disabled); !ok {
		t.Fatalf("disabled: got %T", FromEnv())
	}
}
