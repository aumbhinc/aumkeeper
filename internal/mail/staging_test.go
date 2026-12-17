package mail

import (
	"context"
	"testing"
)

type recorder struct{ to []string }

func (r *recorder) Send(_ context.Context, m Message) error {
	r.to = append(r.to, m.To)
	return nil
}

// Staging never emails anyone outside the allow list (#612).
func TestStagingMailerSendsOnlyToAllowed(t *testing.T) {
	smtp := &recorder{}
	s := NewStagingMailer(smtp, " qa@aumkeeper.test, @team.test ,")
	for _, to := range []string{"qa@aumkeeper.test", "QA@aumkeeper.test", "anyone@team.test",
		"customer@gmail.com", "qa@aumkeeper.test.evil.com", "x@notteam.test", "evil@team.test,customer@gmail.com", ""} {
		if err := s.Send(context.Background(), Message{To: to, Subject: "s", Body: "b"}); err != nil {
			t.Fatalf("send to %q: %v", to, err)
		}
	}
	want := []string{"qa@aumkeeper.test", "QA@aumkeeper.test", "anyone@team.test"}
	if len(smtp.to) != len(want) {
		t.Fatalf("SMTP got %v, want %v", smtp.to, want)
	}
	for i := range want {
		if smtp.to[i] != want[i] {
			t.Fatalf("SMTP got %v, want %v", smtp.to, want)
		}
	}
}

func TestFromEnvOnStaging(t *testing.T) {
	// The allow list on its own; redirect_test.go covers the dev inbox.
	t.Setenv("MAIL_REDIRECT_TO", "off")
	t.Setenv("APP_ENV", "staging")
	t.Setenv("SMTP_HOST", "smtp.example.test")
	t.Setenv("STAGING_MAIL_ALLOW", "@team.test")
	s, ok := FromEnv().(*StagingMailer)
	if !ok {
		t.Fatalf("staging mailer: got %T", FromEnv())
	}
	if _, isSMTP := s.Next.(*SMTPMailer); !isSMTP || !s.Allowed("a@team.test") || s.Allowed("a@gmail.com") {
		t.Fatalf("got %+v", s)
	}

	// Without SMTP, staging logs every message and sends none.
	t.Setenv("SMTP_HOST", "")
	s = FromEnv().(*StagingMailer)
	if _, off := s.Next.(Disabled); !off {
		t.Fatalf("next: %T", s.Next)
	}
	if err := s.Send(context.Background(), Message{To: "a@team.test"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("APP_ENV", "")
	if _, isStaging := FromEnv().(*StagingMailer); isStaging {
		t.Fatal("production must not use the staging mailer")
	}
}
