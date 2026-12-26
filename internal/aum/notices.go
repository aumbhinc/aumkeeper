package aum

// Notices tell the person who gave Aum a job when it finishes, fails or
// waits for their approval (#954). The engine writes one notice per event in
// the same transaction as the change (objective_store.go), so a transition
// yields exactly one notice. Two things read them: the badge in the sessions
// sidebar (Unseen, Seen) and one email per notice (NoticeMailer). The email
// is claimed before it is sent, so it can never go out twice.

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/mail"
)

// Notice kinds.
const (
	NoticeNeedsApproval = "needs_approval"
	NoticeSucceeded     = "succeeded"
	NoticeFailed        = "failed"
)

// PGNotices reads and sends notices from Postgres.
type PGNotices struct {
	Pool *pgxpool.Pool
}

// NewPGNotices returns notices on pool.
func NewPGNotices(pool *pgxpool.Pool) *PGNotices { return &PGNotices{Pool: pool} }

// Unseen returns the ids of the person's objectives in this business that
// have a notice they have not seen. Only the person who requested an
// objective has notices for it, and only in its business.
func (n *PGNotices) Unseen(ctx context.Context, workspaceID, userID int) (map[int64]bool, error) {
	rows, err := n.Pool.Query(ctx, `SELECT DISTINCT objective_id FROM aum_session_notices
		WHERE workspace_id = $1 AND user_id = $2 AND seen_at IS NULL`, workspaceID, userID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// Seen marks the person's notices for one objective as seen, because they
// opened it.
func (n *PGNotices) Seen(ctx context.Context, workspaceID, userID int, objectiveID int64) error {
	_, err := n.Pool.Exec(ctx, `UPDATE aum_session_notices SET seen_at = NOW()
		WHERE workspace_id = $1 AND user_id = $2 AND objective_id = $3 AND seen_at IS NULL`,
		workspaceID, userID, objectiveID)
	return err
}

// DueNotice is one email to send.
type DueNotice struct {
	ID          int64
	ObjectiveID int64
	Kind        string
	Email       string
	Title       string
}

// MaxNoticeAge is how old a notice may be and still be emailed: after a
// long outage the news is stale.
const MaxNoticeAge = 24 * time.Hour

// Claim takes up to limit notices that still need an email and marks them
// emailed, so no other worker or later run takes them again. A notice is
// skipped when the person has seen it, left the business, or it no longer
// applies: an approval that was decided or whose objective was stopped.
func (n *PGNotices) Claim(ctx context.Context, now time.Time, limit int) ([]DueNotice, error) {
	rows, err := n.Pool.Query(ctx, `WITH due AS (
			SELECT n.id FROM aum_session_notices n
			JOIN aum_objectives o ON o.workspace_id = n.workspace_id AND o.id = n.objective_id
			WHERE n.emailed_at IS NULL AND n.seen_at IS NULL AND n.created_at > $1
			AND EXISTS (SELECT 1 FROM workspace_members m WHERE m.workspace_id = n.workspace_id AND m.user_id = n.user_id)
			AND (n.kind <> 'needs_approval' OR (o.status = 'running' AND EXISTS (
				SELECT 1 FROM aum_objective_tasks t WHERE t.workspace_id = n.workspace_id
				AND t.objective_id = n.objective_id AND t.ref = n.ref AND t.status = 'awaiting_approval')))
			ORDER BY n.id LIMIT $2 FOR UPDATE OF n SKIP LOCKED),
		upd AS (UPDATE aum_session_notices n SET emailed_at = $3 FROM due WHERE n.id = due.id
			RETURNING n.id, n.workspace_id, n.objective_id, n.user_id, n.kind)
		SELECT upd.id, upd.objective_id, upd.kind, u.email, o.title FROM upd
		JOIN users u ON u.id = upd.user_id
		JOIN aum_objectives o ON o.workspace_id = upd.workspace_id AND o.id = upd.objective_id
		ORDER BY upd.id`, now.Add(-MaxNoticeAge), limit, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DueNotice, error) {
		var d DueNotice
		err := r.Scan(&d.ID, &d.ObjectiveID, &d.Kind, &d.Email, &d.Title)
		return d, err
	})
}

// NoticeMailer emails each notice once.
type NoticeMailer struct {
	Store   *PGNotices
	Mail    mail.Mailer
	BaseURL string
	// Batch is how many emails one run sends; zero means 20.
	Batch int
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// plainTitle makes a title safe for an email subject and body: control
// characters, line breaks included, become spaces.
func plainTitle(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// Compose writes the email for a notice.
func (m *NoticeMailer) Compose(d DueNotice) mail.Message {
	title := plainTitle(d.Title)
	var subject, lead string
	switch d.Kind {
	case NoticeNeedsApproval:
		subject, lead = "Aum needs your approval: "+title, "Aum paused and is waiting for your approval before it goes on."
	case NoticeFailed:
		subject, lead = "Aum could not finish: "+title, "Aum could not finish this session. Open it to see which step failed."
	default:
		subject, lead = "Aum finished: "+title, "Aum finished this session."
	}
	body := fmt.Sprintf("%s\n\nSession: %s\n", lead, title)
	if base := strings.TrimRight(m.BaseURL, "/"); base != "" {
		body += fmt.Sprintf("\nOpen it: %s/aum/sessions?open=%d\n", base, d.ObjectiveID)
	}
	return mail.Message{To: d.Email, Subject: subject, Body: body}
}

// RunOnce sends one batch and returns how many emails it sent. A failed
// send is logged and not repeated: the notice stays in the app, and an
// email whose outcome is unknown must not go out twice.
func (m *NoticeMailer) RunOnce(ctx context.Context) (int, error) {
	if _, off := m.Mail.(mail.Disabled); off || m.Mail == nil {
		return 0, nil
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	batch := m.Batch
	if batch <= 0 {
		batch = 20
	}
	// One notice is claimed at a time. A claimed notice is never emailed
	// again, so claiming a whole batch would lose the ones not started when
	// the worker stops. Once ctx ends nothing more is claimed, and the email
	// already claimed is still sent.
	sent := 0
	for i := 0; i < batch && ctx.Err() == nil; i++ {
		claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		due, err := m.Store.Claim(claimCtx, now(), 1)
		cancel()
		if err != nil {
			return sent, err
		}
		if len(due) == 0 {
			break
		}
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		err = m.Mail.Send(sendCtx, m.Compose(due[0]))
		cancel()
		if err != nil {
			log.Printf("⚠️ aum notice %d: email not sent: %v", due[0].ID, err)
			continue
		}
		sent++
	}
	return sent, nil
}

// Run sends notices every interval until ctx ends. It is safe on every
// machine: each notice is claimed by one.
func (m *NoticeMailer) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := m.RunOnce(ctx); err != nil && ctx.Err() == nil {
				log.Printf("⚠️ aum notices: %v", err)
			}
		}
	}
}
