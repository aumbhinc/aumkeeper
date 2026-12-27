package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/lifecycle"
)

// TrialEmailStore finds businesses due a trial email and records sends
// (lifecycle.TrialStore).
type TrialEmailStore struct{ repos *Repositories }

func NewTrialEmailStore(r *Repositories) *TrialEmailStore { return &TrialEmailStore{repos: r} }

var _ lifecycle.TrialStore = (*TrialEmailStore)(nil)

// DueTrialEmails: businesses still on a trial that never paid and have no
// open or activated in-person order, whose trial ends within the reminder
// window (trial_ending) or ended within the follow-up window (trial_ended),
// and that haven't been sent that email.
func (s *TrialEmailStore) DueTrialEmails(ctx context.Context, now time.Time) ([]lifecycle.TrialCandidate, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT w.id, w.name, w.currency, u.email, sub.trial_ends_at,
		       CASE WHEN sub.trial_ends_at > $1 THEN 'trial_ending' ELSE 'trial_ended' END AS kind,`+activationFlags+`
		FROM workspaces w
		JOIN subscriptions sub ON sub.workspace_id = w.id
		JOIN users u ON u.id = w.created_by
		WHERE sub.status = 'trialing'
		  AND sub.stripe_subscription_id IS NULL
		  AND sub.trial_ends_at > $1 - $3::interval
		  AND sub.trial_ends_at <= $1 + $2::interval
		  AND u.email <> ''
		  AND NOT EXISTS (SELECT 1 FROM plan_orders o
		                  WHERE o.workspace_id = w.id AND o.status IN ('pending', 'activated'))
		  AND NOT EXISTS (SELECT 1 FROM trial_emails t
		                  WHERE t.workspace_id = w.id
		                    AND t.kind = CASE WHEN sub.trial_ends_at > $1 THEN 'trial_ending' ELSE 'trial_ended' END)
		ORDER BY sub.trial_ends_at, w.id
		LIMIT 500`,
		now, pgInterval(lifecycle.ReminderBefore), pgInterval(lifecycle.FollowUpFor))
	if err != nil {
		return nil, fmt.Errorf("due trial emails: %w", err)
	}
	defer rows.Close()
	var out []lifecycle.TrialCandidate
	for rows.Next() {
		var c lifecycle.TrialCandidate
		a := &c.Activation
		if err := rows.Scan(&c.WorkspaceID, &c.BusinessName, &c.Currency, &c.OwnerEmail, &c.TrialEndsAt, &c.Kind,
			&a[domain.StepStaff], &a[domain.StepTask], &a[domain.StepRated], &a[domain.StepProduct], &a[domain.StepOrder], &a[domain.StepPaid]); err != nil {
			return nil, fmt.Errorf("due trial emails: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("due trial emails: %w", err)
	}
	return out, nil
}

func (s *TrialEmailStore) ClaimTrialEmail(ctx context.Context, workspaceID int, kind string) (bool, error) {
	tag, err := s.repos.DB.Exec(ctx,
		`INSERT INTO trial_emails (workspace_id, kind) VALUES ($1, $2) ON CONFLICT DO NOTHING`, workspaceID, kind)
	if err != nil {
		return false, fmt.Errorf("claim trial email: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *TrialEmailStore) ReleaseTrialEmail(ctx context.Context, workspaceID int, kind string) error {
	if _, err := s.repos.DB.Exec(ctx,
		`DELETE FROM trial_emails WHERE workspace_id = $1 AND kind = $2`, workspaceID, kind); err != nil {
		return fmt.Errorf("release trial email: %w", err)
	}
	return nil
}

// pgInterval writes d as a Postgres interval literal, e.g. "259200 seconds".
func pgInterval(d time.Duration) string { return fmt.Sprintf("%d seconds", int64(d/time.Second)) }
