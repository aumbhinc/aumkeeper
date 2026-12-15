package mail

import (
	"context"
	"log"
	"strings"
)

// StagingMailer keeps the staging app (APP_ENV=staging, #612) from emailing
// real people. Messages to an allowed recipient go through Next; every
// other message is written to the log instead, so testers can still follow
// sign-in links with `fly logs`, and nobody outside the team gets mail.
type StagingMailer struct {
	Next Mailer
	// Allow lists full addresses ("qa@example.com") or whole domains
	// ("@example.com"), from STAGING_MAIL_ALLOW.
	Allow []string
}

// NewStagingMailer parses a comma-separated allow list.
func NewStagingMailer(next Mailer, allow string) *StagingMailer {
	s := &StagingMailer{Next: next}
	for _, a := range strings.Split(allow, ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			s.Allow = append(s.Allow, a)
		}
	}
	return s
}

// Allowed reports whether to may receive real email from staging.
func (s *StagingMailer) Allowed(to string) bool {
	to = strings.ToLower(strings.TrimSpace(to))
	at := strings.LastIndex(to, "@")
	if at <= 0 || strings.ContainsAny(to, " ,<>\r\n") {
		return false
	}
	for _, a := range s.Allow {
		if strings.HasPrefix(a, "@") {
			if to[at:] == a {
				return true
			}
		} else if to == a {
			return true
		}
	}
	return false
}

func (s *StagingMailer) Send(ctx context.Context, m Message) error {
	if s.Next != nil && s.Allowed(m.To) {
		if _, off := s.Next.(Disabled); !off {
			return s.Next.Send(ctx, m)
		}
	}
	log.Printf("📧 [staging: not sent] to=%s", m.To)
	return LogMailer{}.Send(ctx, m)
}
