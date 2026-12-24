package repository

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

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
	// Currency is the workspace's, which its prices are in (#1342).
	Currency string
	// Country and TaxName name the tax on the sale card (#1339).
	Country, TaxName string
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
	COALESCE(order_id, 0), COALESCE(posted_by, 0), posted_at, approval, created_at, updated_at,
	(SELECT w.currency FROM workspaces w WHERE w.id = assistant_drafts.workspace_id),
	COALESCE((SELECT w.country FROM workspaces w WHERE w.id = assistant_drafts.workspace_id), ''),
	COALESCE((SELECT w.tax_name FROM workspaces w WHERE w.id = assistant_drafts.workspace_id), '')`

func scanDraft(row pgx.Row) (AssistantDraft, error) {
	var d AssistantDraft
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.CreatedBy, &d.Kind, &d.Payload, &d.Version, &d.Status, &d.ClientToken,
		&d.OrderID, &d.PostedBy, &d.PostedAt, &d.Approval, &d.CreatedAt, &d.UpdatedAt, &d.Currency, &d.Country, &d.TaxName)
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

// Cancel cancels a pending draft at version, or one left 'posting' by an
// interrupted confirmation (a sale in flight holds the row, so Cancel
// waits and then finds it posted). Cancelling twice is fine; anything
// else that is not pending or posting at version is ErrDraftChanged.
func (s *AssistantDrafts) Cancel(ctx context.Context, ws, id, version int) (AssistantDraft, error) {
	d, err := scanDraft(s.repos.DB.QueryRow(ctx, `
		UPDATE assistant_drafts SET status = 'cancelled', updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status IN ('pending', 'posting')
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
// fixed and confirmed again, and reports whether it did. A sale in flight
// for the draft holds its row (SaleGuard), so Release waits for it and
// then finds the draft posted and releases nothing.
func (s *AssistantDrafts) Release(ctx context.Context, ws, id, version int) (bool, error) {
	tag, err := s.repos.DB.Exec(ctx, `UPDATE assistant_drafts SET status = 'pending', updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status = 'posting'`, ws, id, version)
	return tag.RowsAffected() == 1, err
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

// DraftHash fingerprints a draft's stored payload, so an approval can be
// bound to the exact content the person reviewed (#913). Insignificant
// whitespace does not count.
func DraftHash(payload json.RawMessage) string {
	var buf bytes.Buffer
	raw := []byte(payload)
	if err := json.Compact(&buf, payload); err == nil {
		raw = buf.Bytes()
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ErrDraftAltered is returned by CreateSale when the guarded draft's
// payload no longer matches the hash that was approved, although its
// version did not change. Nothing is placed.
var ErrDraftAltered = errors.New("draft content differs from the approved draft")

// ErrApproverNotAllowed is returned by CreateSale when the approver in
// its SaleGuard is no longer a member with one of the guard's roles.
var ErrApproverNotAllowed = errors.New("approver not allowed")

// SaleGuard ties a sale to the assistant draft it posts (#567). With one
// on the context, CreateSale, inside its own transaction:
//   - locks the draft row and requires it to be 'posting' at Version, so
//     an edit, cancel or release that got in first stops the sale
//     (ErrDraftChanged) and one that comes later waits for it;
//   - requires the locked payload to hash to PayloadHash (DraftHash), so
//     only the exact draft that was approved can be sold (ErrDraftAltered);
//   - rereads the approver's role (FOR SHARE), before the workspace row
//     is locked, in the same order as role changes take their locks;
//   - calls Posted with the placed order, and marks the draft posted with
//     the approval it returns, in the same commit as the sale. An error
//     from Posted rolls the whole sale back.
type SaleGuard struct {
	DraftID int
	Version int
	// PayloadHash is DraftHash of the payload that was approved. It is
	// required: a guard without it places nothing.
	PayloadHash string
	ApproverID  int
	Roles       []string
	Posted      func(o domain.Order) (json.RawMessage, error)
}

type saleGuardKey struct{}

// WithSaleGuard puts g on ctx for CreateSale.
func WithSaleGuard(ctx context.Context, g SaleGuard) context.Context {
	return context.WithValue(ctx, saleGuardKey{}, g)
}

// lockSaleGuard runs the guard's checks before the sale takes any other
// lock. It returns the guard, or nil if there is none.
func lockSaleGuard(ctx context.Context, tx pgx.Tx, ws int) (*SaleGuard, error) {
	g, ok := ctx.Value(saleGuardKey{}).(SaleGuard)
	if !ok {
		return nil, nil
	}
	var payload json.RawMessage
	err := tx.QueryRow(ctx, `SELECT payload FROM assistant_drafts
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status = 'posting' FOR UPDATE`, ws, g.DraftID, g.Version).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDraftChanged
	}
	if err != nil {
		return nil, fmt.Errorf("lock draft: %w", err)
	}
	if g.PayloadHash == "" || DraftHash(payload) != g.PayloadHash {
		return nil, ErrDraftAltered
	}
	var role string
	err = tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`, ws, g.ApproverID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrApproverNotAllowed
	}
	if err != nil {
		return nil, fmt.Errorf("approver role: %w", err)
	}
	for _, r := range g.Roles {
		if r == role {
			return &g, nil
		}
	}
	return nil, ErrApproverNotAllowed
}

// postSaleGuard marks the guarded draft posted with the placed order.
func postSaleGuard(ctx context.Context, tx pgx.Tx, g *SaleGuard, o domain.Order) error {
	if g == nil {
		return nil
	}
	approval, err := g.Posted(o)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE assistant_drafts SET status = 'posted', order_id = $4, posted_by = NULLIF($5, 0),
		posted_at = NOW(), approval = $6, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND version = $3 AND status = 'posting'`,
		o.WorkspaceID, g.DraftID, g.Version, o.ID, g.ApproverID, approval)
	if err != nil {
		return fmt.Errorf("post draft: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrDraftChanged
	}
	return nil
}
