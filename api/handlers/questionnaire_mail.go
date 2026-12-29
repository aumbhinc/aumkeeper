package handlers

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// QuestionnaireMailer emails AumKeeper's team when answers arrive (#1570).
// The email holds no answers, only where to read them. One that fails is
// tried again until it goes out.
type QuestionnaireMailer struct {
	Pool    *pgxpool.Pool
	Mail    mailer.Mailer
	To      string
	BaseURL string
}

// RunOnce sends what is due at now and returns how many went out.
func (m *QuestionnaireMailer) RunOnce(ctx context.Context, now time.Time) (int, error) {
	if _, off := m.Mail.(mailer.Disabled); off || m.Mail == nil || m.To == "" {
		return 0, nil // they stay due
	}
	due, err := repository.ClaimQuestionnaireNotices(ctx, m.Pool, now)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, n := range due {
		cards, done := questionCards(n.Questionnaire)
		sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := m.Mail.Send(sendCtx, mailer.Message{To: m.To, Subject: oneLine(n.Business) + " sent their answers",
			Body: fmt.Sprintf("%s answered %d of %d questions and sent %d files.\n\nNext: %s\n\nRead them: %s/admin/questionnaires/%d\n",
				oneLine(n.Business), done, len(cards), len(n.Files), questionnaireNext(n.Questionnaire, now), strings.TrimRight(m.BaseURL, "/"), n.ID)})
		cancel()
		if err != nil {
			log.Printf("⚠️ questionnaire %d email, will try again: %v", n.ID, err)
			continue
		}
		if err := repository.SentQuestionnaireNotice(ctx, m.Pool, n, now); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}

// Run sends due emails every interval until ctx ends. Safe on every machine.
func (m *QuestionnaireMailer) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := m.RunOnce(ctx, time.Now()); err != nil && ctx.Err() == nil {
				log.Printf("⚠️ questionnaire emails: %v", err)
			}
		}
	}
}
