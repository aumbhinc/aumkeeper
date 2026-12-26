package repository

import (
	"context"
	"fmt"
	"time"
)

// PricingNoticeStore records which businesses were sent the pricing notice
// (#145, Founder Executive Order 021) and reads what the platform admin page
// needs to choose recipients and preview activation. It reads across
// businesses on purpose: only the platform-admin handler uses it.
type PricingNoticeStore struct{ repos *Repositories }

func NewPricingNoticeStore(r *Repositories) *PricingNoticeStore { return &PricingNoticeStore{repos: r} }

// PricingNoticeBusiness is one business on the notice page.
type PricingNoticeBusiness struct {
	WorkspaceID  int
	Name         string
	Currency     string // the business's currency code
	CreatedAt    time.Time
	Unclaimed    bool   // a private prospect workspace with no owner yet
	CreatorEmail string // "" when the creating user is gone or has no email

	// NoticeSentAt and PricingStartsOn are set once the notice was sent.
	NoticeSentAt    *time.Time
	PricingStartsOn *time.Time
}

// Businesses lists every business with its notice, if any, by name.
func (s *PricingNoticeStore) Businesses(ctx context.Context) ([]PricingNoticeBusiness, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT w.id, w.name, w.currency, w.created_at, w.unclaimed, COALESCE(u.email, ''), n.sent_at, n.pricing_starts_on
		FROM workspaces w
		LEFT JOIN users u ON u.id = w.created_by
		LEFT JOIN pricing_notices n ON n.workspace_id = w.id
		ORDER BY lower(w.name), w.id`)
	if err != nil {
		return nil, fmt.Errorf("pricing notice businesses: %w", err)
	}
	defer rows.Close()
	var out []PricingNoticeBusiness
	for rows.Next() {
		var b PricingNoticeBusiness
		if err := rows.Scan(&b.WorkspaceID, &b.Name, &b.Currency, &b.CreatedAt, &b.Unclaimed, &b.CreatorEmail, &b.NoticeSentAt, &b.PricingStartsOn); err != nil {
			return nil, fmt.Errorf("pricing notice businesses: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pricing notice businesses: %w", err)
	}
	return out, nil
}

// ClaimNotice records that the notice is being sent to workspaceID, before
// the email goes out. It returns false when a notice was already claimed or
// sent, and never records one for an unclaimed prospect workspace.
func (s *PricingNoticeStore) ClaimNotice(ctx context.Context, workspaceID, sentBy int, sentAt, startsOn time.Time) (bool, error) {
	tag, err := s.repos.DB.Exec(ctx, `
		INSERT INTO pricing_notices (workspace_id, sent_at, sent_by, pricing_starts_on)
		SELECT w.id, $2, $3, $4 FROM workspaces w WHERE w.id = $1 AND NOT w.unclaimed
		ON CONFLICT (workspace_id) DO NOTHING`, workspaceID, sentAt, sentBy, startsOn)
	if err != nil {
		return false, fmt.Errorf("claim pricing notice: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseNotice forgets a claim whose send failed, so the business can be
// chosen again.
func (s *PricingNoticeStore) ReleaseNotice(ctx context.Context, workspaceID int) error {
	if _, err := s.repos.DB.Exec(ctx, `DELETE FROM pricing_notices WHERE workspace_id = $1`, workspaceID); err != nil {
		return fmt.Errorf("release pricing notice: %w", err)
	}
	return nil
}

// LatestPricingStart is the latest pricing_starts_on over all notices: the
// earliest day early access may end. Nil when no notice has been sent.
func (s *PricingNoticeStore) LatestPricingStart(ctx context.Context) (*time.Time, error) {
	var d *time.Time
	if err := s.repos.DB.QueryRow(ctx, `SELECT max(pricing_starts_on) FROM pricing_notices`).Scan(&d); err != nil {
		return nil, fmt.Errorf("latest pricing start: %w", err)
	}
	return d, nil
}

// ActivationPreview is what turning early access off would change, as
// counts only. It carries the same three queries as
// db/maintenance/activation_preview.sql; change both together.
type ActivationPreview struct {
	TotalBusinesses      int
	OnPaidPlan           int
	InPersonPastGrace    int // of those on a paid plan
	InComplimentaryMonth int
	OnFree               int
	TrialEndingEmails    int
	TrialEndedEmails     int
	OrdersWaitingPayment int
	OrdersActivated      int
}

// Preview runs the three read-only activation preview queries.
func (s *PricingNoticeStore) Preview(ctx context.Context) (ActivationPreview, error) {
	var p ActivationPreview
	if err := s.repos.DB.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE b.paid),
		       count(*) FILTER (WHERE b.paid AND b.in_person_lapsed),
		       count(*) FILTER (WHERE NOT b.paid AND b.intro),
		       count(*) FILTER (WHERE NOT b.paid AND NOT b.intro)
		FROM (
		    SELECT w.id,
		           COALESCE(s.plan IN ('standard', 'intelligent', 'specialist')
		                    AND (s.status IN ('active', 'past_due')
		                         OR (s.status = 'trialing' AND s.trial_ends_at > NOW())), false) AS paid,
		           COALESCE(s.payment_method = 'in_person' AND s.paid_through IS NOT NULL
		                    AND s.paid_through + 14 < CURRENT_DATE, false) AS in_person_lapsed,
		           EXISTS (SELECT 1 FROM entitlement_grants g
		                   WHERE g.workspace_id = w.id AND g.kind = 'intelligent_intro'
		                     AND g.starts_at <= NOW() AND g.ends_at > NOW()) AS intro
		    FROM workspaces w
		    LEFT JOIN subscriptions s ON s.workspace_id = w.id
		) b`).Scan(&p.TotalBusinesses, &p.OnPaidPlan, &p.InPersonPastGrace, &p.InComplimentaryMonth, &p.OnFree); err != nil {
		return p, fmt.Errorf("activation preview: %w", err)
	}
	if err := s.repos.DB.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE sub.trial_ends_at > NOW()),
		       count(*) FILTER (WHERE sub.trial_ends_at <= NOW())
		FROM workspaces w
		JOIN subscriptions sub ON sub.workspace_id = w.id
		JOIN users u ON u.id = w.created_by
		WHERE sub.status = 'trialing'
		  AND sub.stripe_subscription_id IS NULL
		  AND sub.trial_ends_at > NOW() - INTERVAL '7 days'
		  AND sub.trial_ends_at <= NOW() + INTERVAL '3 days'
		  AND u.email <> ''
		  AND NOT EXISTS (SELECT 1 FROM plan_orders o
		                  WHERE o.workspace_id = w.id AND o.status IN ('pending', 'activated'))
		  AND NOT EXISTS (SELECT 1 FROM trial_emails t
		                  WHERE t.workspace_id = w.id
		                    AND t.kind = CASE WHEN sub.trial_ends_at > NOW() THEN 'trial_ending' ELSE 'trial_ended' END)`,
	).Scan(&p.TrialEndingEmails, &p.TrialEndedEmails); err != nil {
		return p, fmt.Errorf("activation preview: %w", err)
	}
	if err := s.repos.DB.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE o.status = 'pending'),
		       count(*) FILTER (WHERE o.status = 'activated')
		FROM plan_orders o`).Scan(&p.OrdersWaitingPayment, &p.OrdersActivated); err != nil {
		return p, fmt.Errorf("activation preview: %w", err)
	}
	return p, nil
}
