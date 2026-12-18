package mail

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// DefaultDevInbox receives every email the development and staging apps
// send, so testers see real messages and no customer, invitee or prospect
// is ever emailed from a non-production app.
const DefaultDevInbox = "aumkeeper@gmail.com"

// RedirectMailer sends every message to one inbox instead of its real
// recipient. The original recipient is kept in the subject and at the top
// of the body, so the message is still easy to trace.
type RedirectMailer struct {
	Next Mailer
	To   string
}

func (r *RedirectMailer) Send(ctx context.Context, m Message) error {
	orig := strings.TrimSpace(m.To)
	if orig == "" {
		orig = "(no recipient)"
	}
	if strings.ContainsAny(orig, "\r\n") {
		orig = strings.NewReplacer("\r", " ", "\n", " ").Replace(orig)
	}
	m.To = r.To
	m.Subject = fmt.Sprintf("[dev → %s] %s", orig, m.Subject)
	m.Body = fmt.Sprintf("Redirected from a non-production AumKeeper app. Original recipient: %s\n\n%s", orig, m.Body)
	// Replies from the dev inbox must not reach a real business either.
	m.ReplyTo = ""
	return r.Next.Send(ctx, m)
}

// redirectTarget returns the inbox that receives all mail, or "" when mail
// goes to its real recipients. MAIL_REDIRECT_TO overrides the default
// (DefaultDevInbox in development and staging, none in production);
// MAIL_REDIRECT_TO=off turns the redirect off.
func redirectTarget() string {
	v := strings.TrimSpace(os.Getenv("MAIL_REDIRECT_TO"))
	if strings.EqualFold(v, "off") {
		return ""
	}
	if v != "" {
		if strings.ContainsAny(v, " ,<>\r\n") || !strings.Contains(v, "@") {
			return DefaultDevInbox
		}
		return v
	}
	switch os.Getenv("APP_ENV") {
	case "development", "staging":
		return DefaultDevInbox
	}
	return ""
}

// withRedirect wraps next so all mail goes to target. A disabled mailer stays
// disabled, so callers can still tell that email is off.
func withRedirect(next Mailer, target string) Mailer {
	if target == "" {
		return next
	}
	if _, off := next.(Disabled); off {
		return next
	}
	return &RedirectMailer{Next: next, To: target}
}
