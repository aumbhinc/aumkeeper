package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/invoicemail"
)

// InvoiceEmailStore logs invoice emails and holds each workspace's
// automatic-reminder setting (invoicemail.Store).
type InvoiceEmailStore struct{ repos *Repositories }

func NewInvoiceEmailStore(r *Repositories) *InvoiceEmailStore { return &InvoiceEmailStore{repos: r} }

var _ invoicemail.Store = (*InvoiceEmailStore)(nil)

func (s *InvoiceEmailStore) Claim(ctx context.Context, e invoicemail.Sent) (int64, bool, error) {
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("claim invoice email: %w", err)
	}
	defer tx.Rollback(ctx)
	// Two taps at once are checked one after the other.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('invoice_email:' || $1::bigint::text, 0))`, e.InvoiceID); err != nil {
		return 0, false, fmt.Errorf("claim invoice email: %w", err)
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO invoice_emails (workspace_id, invoice_id, kind, to_email, sent_by, sent_at)
		SELECT $1, i.id, $3, $4, $5, $6 FROM invoices i
		WHERE i.id = $2 AND i.workspace_id = $1 AND NOT EXISTS (
			SELECT 1 FROM invoice_emails e
			WHERE e.workspace_id = $1 AND e.invoice_id = i.id AND e.kind = $3 AND e.to_email = $4 AND e.sent_at > $7)
		RETURNING id`,
		e.WorkspaceID, e.InvoiceID, e.Kind, e.To, e.SentBy, e.SentAt, e.SentAt.Add(-invoicemail.RepeatWindow)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("claim invoice email: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("claim invoice email: %w", err)
	}
	return id, true, nil
}

func (s *InvoiceEmailStore) Release(ctx context.Context, workspaceID int, id int64) error {
	if _, err := s.repos.DB.Exec(ctx, `DELETE FROM invoice_emails WHERE workspace_id = $1 AND id = $2`, workspaceID, id); err != nil {
		return fmt.Errorf("release invoice email: %w", err)
	}
	return nil
}

func (s *InvoiceEmailStore) ClaimAuto(ctx context.Context, workspaceID, invoiceID int, kind, to string) (bool, error) {
	tag, err := s.repos.DB.Exec(ctx, `
		INSERT INTO invoice_emails (workspace_id, invoice_id, kind, to_email)
		SELECT $1, i.id, $3, $4 FROM invoices i WHERE i.id = $2 AND i.workspace_id = $1
		ON CONFLICT (invoice_id, kind) WHERE kind LIKE 'auto_%' DO NOTHING`,
		workspaceID, invoiceID, kind, to)
	if err != nil {
		return false, fmt.Errorf("claim invoice reminder: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *InvoiceEmailStore) ReleaseAuto(ctx context.Context, workspaceID, invoiceID int, kind string) error {
	if _, err := s.repos.DB.Exec(ctx,
		`DELETE FROM invoice_emails WHERE workspace_id = $1 AND invoice_id = $2 AND kind = $3`,
		workspaceID, invoiceID, kind); err != nil {
		return fmt.Errorf("release invoice reminder: %w", err)
	}
	return nil
}

func (s *InvoiceEmailStore) ReminderWorkspaces(ctx context.Context) ([]invoicemail.Workspace, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT w.id, w.name, COALESCE(u.email, ''), COALESCE(w.time_zone, '')
		FROM workspaces w LEFT JOIN users u ON u.id = w.created_by
		WHERE w.invoice_reminders
		ORDER BY w.id`)
	if err != nil {
		return nil, fmt.Errorf("reminder workspaces: %w", err)
	}
	defer rows.Close()
	var out []invoicemail.Workspace
	for rows.Next() {
		var w invoicemail.Workspace
		if err := rows.Scan(&w.ID, &w.Name, &w.ReplyTo, &w.TimeZone); err != nil {
			return nil, fmt.Errorf("reminder workspaces: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// RemindersOn reports whether a workspace has automatic reminders on.
func (s *InvoiceEmailStore) RemindersOn(ctx context.Context, workspaceID int) (bool, error) {
	var on bool
	err := s.repos.DB.QueryRow(ctx, `SELECT invoice_reminders FROM workspaces WHERE id = $1`, workspaceID).Scan(&on)
	if err != nil {
		return false, fmt.Errorf("invoice reminders setting: %w", err)
	}
	return on, nil
}

// SetReminders turns automatic reminders on or off for a workspace.
func (s *InvoiceEmailStore) SetReminders(ctx context.Context, workspaceID int, on bool) error {
	if _, err := s.repos.DB.Exec(ctx, `UPDATE workspaces SET invoice_reminders = $2 WHERE id = $1`, workspaceID, on); err != nil {
		return fmt.Errorf("set invoice reminders: %w", err)
	}
	return nil
}

// LastSent is the newest email for each invoice in a workspace.
func (s *InvoiceEmailStore) LastSent(ctx context.Context, workspaceID int) (map[int]invoicemail.Sent, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT DISTINCT ON (invoice_id) invoice_id, kind, to_email, sent_by, sent_at
		FROM invoice_emails WHERE workspace_id = $1
		ORDER BY invoice_id, sent_at DESC, id DESC`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("invoice emails: %w", err)
	}
	defer rows.Close()
	out := map[int]invoicemail.Sent{}
	for rows.Next() {
		e := invoicemail.Sent{WorkspaceID: workspaceID}
		var at time.Time
		if err := rows.Scan(&e.InvoiceID, &e.Kind, &e.To, &e.SentBy, &at); err != nil {
			return nil, fmt.Errorf("invoice emails: %w", err)
		}
		e.SentAt = at
		out[e.InvoiceID] = e
	}
	return out, rows.Err()
}
