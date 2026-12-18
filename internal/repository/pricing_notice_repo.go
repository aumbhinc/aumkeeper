package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/lifecycle"
)

// PricingNoticeStore finds businesses owed the pricing notice and records
// every attempt (lifecycle.PricingNoticeStore, #1086).
type PricingNoticeStore struct{ repos *Repositories }

func NewPricingNoticeStore(r *Repositories) *PricingNoticeStore { return &PricingNoticeStore{repos: r} }

var _ lifecycle.PricingNoticeStore = (*PricingNoticeStore)(nil)

// OwedPricingNotices: businesses whose creator has an email address and
// that have no successful or in-progress notice. Same recipient as the
// trial emails (trial_email_repo.go).
func (s *PricingNoticeStore) OwedPricingNotices(ctx context.Context) ([]lifecycle.PricingNoticeCandidate, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT w.id, w.name, u.email
		FROM workspaces w
		JOIN users u ON u.id = w.created_by
		WHERE u.email <> ''
		  AND NOT EXISTS (SELECT 1 FROM pricing_notices n
		                  WHERE n.workspace_id = w.id AND n.status IN ('sending', 'sent'))
		ORDER BY w.id`)
	if err != nil {
		return nil, fmt.Errorf("owed pricing notices: %w", err)
	}
	defer rows.Close()
	var out []lifecycle.PricingNoticeCandidate
	for rows.Next() {
		var c lifecycle.PricingNoticeCandidate
		if err := rows.Scan(&c.WorkspaceID, &c.BusinessName, &c.Recipient); err != nil {
			return nil, fmt.Errorf("owed pricing notices: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PricingNoticeStore) ClaimPricingNotice(ctx context.Context, c lifecycle.PricingNoticeCandidate, effectiveOn time.Time, sentBy string) (int64, bool, error) {
	var id int64
	err := s.repos.DB.QueryRow(ctx, `
		INSERT INTO pricing_notices (workspace_id, recipient, effective_on, status, sent_by)
		VALUES ($1, $2, $3::date, 'sending', $4)
		ON CONFLICT DO NOTHING
		RETURNING id`, c.WorkspaceID, c.Recipient, effectiveOn.Format("2006-01-02"), sentBy).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("claim pricing notice: %w", err)
	}
	return id, true, nil
}

func (s *PricingNoticeStore) FinishPricingNotice(ctx context.Context, id int64, sendErr error) error {
	status, msg := "sent", ""
	if sendErr != nil {
		status, msg = "failed", sendErr.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
	}
	if _, err := s.repos.DB.Exec(ctx,
		`UPDATE pricing_notices SET status = $2, error = $3 WHERE id = $1 AND status = 'sending'`, id, status, msg); err != nil {
		return fmt.Errorf("finish pricing notice: %w", err)
	}
	return nil
}

func (s *PricingNoticeStore) PricingNoticeSummary(ctx context.Context) (lifecycle.PricingNoticeSummary, error) {
	var sum lifecycle.PricingNoticeSummary
	err := s.repos.DB.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE b.sent),
		       count(*) FILTER (WHERE NOT b.sent AND NOT b.sending AND b.has_email),
		       count(*) FILTER (WHERE NOT b.sent AND NOT b.sending AND b.has_email AND b.failed),
		       count(*) FILTER (WHERE NOT b.sent AND NOT b.has_email),
		       count(*) FILTER (WHERE b.sending),
		       (SELECT max(attempted_at) FROM pricing_notices WHERE status = 'sent'),
		       COALESCE((SELECT array_agg(DISTINCT to_char(effective_on, 'YYYY-MM-DD') ORDER BY to_char(effective_on, 'YYYY-MM-DD'))
		                 FROM pricing_notices WHERE status = 'sent'), '{}')
		FROM (
		    SELECT EXISTS (SELECT 1 FROM pricing_notices n WHERE n.workspace_id = w.id AND n.status = 'sent') AS sent,
		           EXISTS (SELECT 1 FROM pricing_notices n WHERE n.workspace_id = w.id AND n.status = 'sending') AS sending,
		           EXISTS (SELECT 1 FROM pricing_notices n WHERE n.workspace_id = w.id AND n.status = 'failed') AS failed,
		           COALESCE(u.email <> '', false) AS has_email
		    FROM workspaces w
		    LEFT JOIN users u ON u.id = w.created_by
		) b`).Scan(&sum.Businesses, &sum.Notified, &sum.Owed, &sum.FailedOnly, &sum.NoRecipient, &sum.InProgress, &sum.LastSentAt, &sum.EffectiveOns)
	if err != nil {
		return sum, fmt.Errorf("pricing notice summary: %w", err)
	}
	return sum, nil
}
