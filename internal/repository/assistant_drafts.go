package repository

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AssistantDraft is a stored assistant draft (#569). Payload is the draft
// as JSON; its shape belongs to the service.
type AssistantDraft struct {
	ID          int
	WorkspaceID int
	CreatedBy   int
	Kind        string
	Payload     json.RawMessage
	Version     int
	Status      string
	ClientToken string
	OrderID     int
	PostedBy    int
	PostedAt    *time.Time
	// Approval is what was approved when the draft was posted: actor,
	// version, priced lines, totals and the resulting order (#567).
	Approval  json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Draft statuses.
const (
	DraftPending   = "pending"
	DraftPosting   = "posting"
	DraftPosted    = "posted"
	DraftCancelled = "cancelled"
)

// ErrDraftChanged is returned when a draft is not pending at the expected
// version any more: someone edited, cancelled or posted it meanwhile.
var ErrDraftChanged = errors.New("draft changed")

// AssistantDrafts stores drafts. Every call is scoped to one workspace.
type AssistantDrafts struct{ repos *Repositories }

// NewAssistantDrafts returns the draft store.
func NewAssistantDrafts(r *Repositories) *AssistantDrafts { return &AssistantDrafts{repos: r} }

const draftColumns = `id, workspace_id, COALESCE(created_by, 0), kind, payload, version, status, client_token,
	COALESCE(order_id, 0), COALESCE(posted_by, 0), posted_at, approval, created_at, updated_at`

func scanDraft(row pgx.Row) (AssistantDraft, error) {
	var d AssistantDraft
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.CreatedBy, &d.Kind, &d.Payload, &d.Version, &d.Status, &d.ClientToken,
		&d.OrderID, &d.PostedBy, &d.PostedAt, &d.Approval, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AssistantDraft{}, ErrNotFound
	}
	return d, err
}

// Create stores a new pending draft with a fresh one-time order key.
func (s *AssistantDrafts) Create(ctx context.Context, ws, by int, kind string, payload json.RawMessage) (AssistantDraft, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return AssistantDraft{}, err
	}
	token := "ai-" + base64.RawURLEncoding.EncodeToString(raw)
	return scanDraft(s.repos.DB.QueryRow(ctx, `
		INSERT INTO assistant_drafts (workspace_id, created_by, kind, payload, client_token)
		VALUES ($1, NULLIF($2, 0), $3, $4, $5)
		RETURNING `+draftColumns, ws, by, kind, payload, token))
}

// Get returns one of the workspace's drafts, or ErrNotFound.
func (s *AssistantDrafts) Get(ctx context.Context, ws, id int) (AssistantDraft, error) {
	return scanDraft(s.repos.DB.QueryRow(ctx, `SELECT `+draftColumns+` FROM assistant_drafts WHERE workspace_id = $1 AND id = $2`, ws, id))
}

// Update replaces a pending draft's payload if it is still at version and
// returns it at the next version. Otherwise ErrDraftChanged.
func (s *AssistantDrafts) Update(ctx context.Context, ws, id, version int, payload json.RawMessage) (AssistantDraft, error) {
	d, err := scanDraft(s.repos.DB.QueryRow(ctx, `
		UPDATE assistant_drafts SET payload = $4, version = version + 1, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status = 'pending'
		RETURNING `+draftColumns, ws, id, version, payload))
	if errors.Is(err, ErrNotFound) {
		return AssistantDraft{}, ErrDraftChanged
	}
	return d, err
}

// Cancel cancels a pending draft at version. Cancelling twice is fine;
// anything else that is not pending at version is ErrDraftChanged.
func (s *AssistantDrafts) Cancel(ctx context.Context, ws, id, version int) (AssistantDraft, error) {
	d, err := scanDraft(s.repos.DB.QueryRow(ctx, `
		UPDATE assistant_drafts SET status = 'cancelled', updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status = 'pending'
		RETURNING `+draftColumns, ws, id, version))
	if errors.Is(err, ErrNotFound) {
		if cur, gerr := s.Get(ctx, ws, id); gerr == nil && cur.Status == DraftCancelled {
			return cur, nil
		}
		return AssistantDraft{}, ErrDraftChanged
	}
	return d, err
}

// Claim locks a draft at version for posting: pending becomes posting, so
// it can no longer be edited or cancelled. Claiming a draft already being
// posted at the same version succeeds too, so an interrupted confirmation
// can resume.
func (s *AssistantDrafts) Claim(ctx context.Context, ws, id, version int) (AssistantDraft, error) {
	d, err := scanDraft(s.repos.DB.QueryRow(ctx, `
		UPDATE assistant_drafts SET status = 'posting', updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status IN ('pending', 'posting')
		RETURNING `+draftColumns, ws, id, version))
	if errors.Is(err, ErrNotFound) {
		return AssistantDraft{}, ErrDraftChanged
	}
	return d, err
}

// Release returns a draft that could not be posted to pending, so it can be
// fixed and confirmed again.
func (s *AssistantDrafts) Release(ctx context.Context, ws, id, version int) error {
	_, err := s.repos.DB.Exec(ctx, `UPDATE assistant_drafts SET status = 'pending', updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status = 'posting'`, ws, id, version)
	return err
}

// MarkPosted records the order a draft placed and what was approved. It is
// idempotent for the same order; a draft posted to another order,
// cancelled or edited past version is ErrDraftChanged. The approval is
// written once: a repeat keeps the first.
func (s *AssistantDrafts) MarkPosted(ctx context.Context, ws, id, version, orderID, by int, approval json.RawMessage) (AssistantDraft, error) {
	d, err := scanDraft(s.repos.DB.QueryRow(ctx, `
		UPDATE assistant_drafts SET status = 'posted', order_id = $4, posted_by = NULLIF($5, 0), posted_at = NOW(),
			approval = $6, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status IN ('pending', 'posting')
		RETURNING `+draftColumns, ws, id, version, orderID, by, approval))
	if errors.Is(err, ErrNotFound) {
		if cur, gerr := s.Get(ctx, ws, id); gerr == nil && cur.Status == DraftPosted && cur.OrderID == orderID {
			return cur, nil
		}
		return AssistantDraft{}, ErrDraftChanged
	}
	return d, err
}

// MemberRole returns userID's current role in workspace ws, read at the
// moment of the call rather than from the session, or ErrNotFound if they
// are not a member any more.
func (s *AssistantDrafts) MemberRole(ctx context.Context, ws, userID int) (string, error) {
	var role string
	err := s.repos.DB.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return role, err
}

// ErrApproverNotAllowed is returned by CreateSale when the approver set
// with WithSaleApprover is no longer a member with one of the roles.
var ErrApproverNotAllowed = errors.New("approver not allowed")

type saleApproverKey struct{}

type saleApprover struct {
	userID int
	roles  []string
}

// WithSaleApprover makes CreateSale check, inside its own transaction,
// that userID still holds one of roles in the order's workspace (#567).
// The membership row is locked until the sale commits, so a role removed
// meanwhile either waits for the sale or stops it.
func WithSaleApprover(ctx context.Context, userID int, roles ...string) context.Context {
	return context.WithValue(ctx, saleApproverKey{}, saleApprover{userID: userID, roles: roles})
}

func checkSaleApprover(ctx context.Context, tx pgx.Tx, ws int) error {
	a, ok := ctx.Value(saleApproverKey{}).(saleApprover)
	if !ok {
		return nil
	}
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`, ws, a.userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrApproverNotAllowed
	}
	if err != nil {
		return fmt.Errorf("approver role: %w", err)
	}
	for _, r := range a.roles {
		if r == role {
			return nil
		}
	}
	return ErrApproverNotAllowed
}
