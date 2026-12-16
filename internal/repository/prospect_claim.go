package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Owner invitation and claim for prospect workspaces (#869). An AumKeeper
// administrator makes one invitation per business for the owner's email.
// Nothing here sends email: the administrator gets the link once and the
// founder sends it. The owner claims while signed in with that same,
// verified email; the claim is one transaction that makes them the only
// owner, keeps every prepared record and publishes nothing.

// ProspectInviteTTL is how long an owner invitation link works.
const ProspectInviteTTL = 7 * 24 * time.Hour

var (
	ErrClaimInvalid        = errors.New("this invitation is invalid, expired, cancelled or already used")
	ErrClaimWrongEmail     = errors.New("signed in with a different email than the invitation")
	ErrClaimUnverified     = errors.New("email not verified")
	ErrClaimHasWorkspace   = errors.New("this email already belongs to a business")
	ErrClaimAlreadyClaimed = errors.New("this business already has an owner")
	ErrInviteEmail         = errors.New("enter a valid email address")
)

// OwnerInvite is a prospect's owner invitation as staff see it.
type OwnerInvite struct {
	ID          int
	Email       string
	ExpiresAt   time.Time
	CreatedAt   time.Time
	CreatedBy   string
	ClaimedAt   *time.Time
	RevokedAt   *time.Time
	Workspace   string
	WorkspaceID int
}

// HashClaimToken hashes a token from a link; ok is false for anything that
// cannot be one of ours (43 base64url characters, like other AumKeeper
// tokens).
func HashClaimToken(token string) ([]byte, bool) {
	if len(token) != 43 {
		return nil, false
	}
	if _, err := base64.RawURLEncoding.DecodeString(token); err != nil {
		return nil, false
	}
	sum := sha256.Sum256([]byte(token))
	return sum[:], true
}

func newClaimToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("random token: %w", err)
	}
	t := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(t))
	return t, sum[:], nil
}

// NormalizeInviteEmail lower-cases and checks an email address.
func NormalizeInviteEmail(raw string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(raw))
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e || len(e) > 254 || !strings.Contains(e[strings.LastIndex(e, "@")+1:], ".") {
		return "", ErrInviteEmail
	}
	return e, nil
}

// CreateOwnerInvite replaces any open owner invitation for an unclaimed
// workspace with a new one and returns the raw token, which is never
// stored. ErrNotProspect for any other workspace.
func CreateOwnerInvite(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, rawEmail string, now time.Time) (string, OwnerInvite, error) {
	email, err := NormalizeInviteEmail(rawEmail)
	if err != nil {
		return "", OwnerInvite{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", OwnerInvite{}, err
	}
	defer tx.Rollback(ctx)
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1 AND unclaimed FOR UPDATE`, ws).Scan(&name); err != nil {
		return "", OwnerInvite{}, ErrNotProspect
	}
	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users u JOIN workspace_members m ON m.user_id=u.id WHERE u.email=$1)`, email).Scan(&member); err != nil {
		return "", OwnerInvite{}, err
	}
	if member {
		return "", OwnerInvite{}, ErrClaimHasWorkspace
	}
	if _, err := tx.Exec(ctx, `UPDATE prospect_owner_invites SET revoked_at=$2 WHERE workspace_id=$1 AND claimed_at IS NULL AND revoked_at IS NULL`, ws, now); err != nil {
		return "", OwnerInvite{}, err
	}
	token, hash, err := newClaimToken()
	if err != nil {
		return "", OwnerInvite{}, err
	}
	inv := OwnerInvite{Email: email, ExpiresAt: now.Add(ProspectInviteTTL), CreatedBy: strings.ToLower(strings.TrimSpace(admin)), Workspace: name, WorkspaceID: ws}
	if err := tx.QueryRow(ctx, `
		INSERT INTO prospect_owner_invites (workspace_id, email, token_hash, expires_at, created_by_admin, created_at)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id, created_at`, ws, email, hash, inv.ExpiresAt, inv.CreatedBy, now).Scan(&inv.ID, &inv.CreatedAt); err != nil {
		return "", OwnerInvite{}, err
	}
	if err := audit(ctx, tx, ws, admin, "owner_invite_created", map[string]any{"invite_id": inv.ID, "email": email, "expires_at": inv.ExpiresAt}); err != nil {
		return "", OwnerInvite{}, err
	}
	return token, inv, tx.Commit(ctx)
}

// RevokeOwnerInvite cancels the open owner invitation of an unclaimed
// workspace. ErrNotFound if there is none.
func RevokeOwnerInvite(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id int
	err = tx.QueryRow(ctx, `
		UPDATE prospect_owner_invites SET revoked_at=$2
		WHERE workspace_id=$1 AND claimed_at IS NULL AND revoked_at IS NULL
		  AND EXISTS (SELECT 1 FROM workspaces WHERE id=$1 AND unclaimed)
		RETURNING id`, ws, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, ws, admin, "owner_invite_revoked", map[string]any{"invite_id": id}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// OwnerInvites lists a workspace's owner invitations, newest first, for
// staff. It works for claimed workspaces too, so staff can see who claimed.
func OwnerInvites(ctx context.Context, pool *pgxpool.Pool, ws int) ([]OwnerInvite, error) {
	rows, err := pool.Query(ctx, `
		SELECT i.id, i.email, i.expires_at, i.created_at, i.created_by_admin, i.claimed_at, i.revoked_at, w.name, w.id
		FROM prospect_owner_invites i JOIN workspaces w ON w.id=i.workspace_id
		WHERE i.workspace_id=$1 ORDER BY i.id DESC`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OwnerInvite, error) {
		var i OwnerInvite
		err := r.Scan(&i.ID, &i.Email, &i.ExpiresAt, &i.CreatedAt, &i.CreatedBy, &i.ClaimedAt, &i.RevokedAt, &i.Workspace, &i.WorkspaceID)
		return i, err
	})
}

// OwnerInviteByToken returns an open, unexpired invitation for a still
// unclaimed workspace. ErrClaimInvalid otherwise.
func OwnerInviteByToken(ctx context.Context, pool *pgxpool.Pool, hash []byte, now time.Time) (OwnerInvite, error) {
	var i OwnerInvite
	err := pool.QueryRow(ctx, `
		SELECT i.id, i.email, i.expires_at, i.created_at, w.name, w.id
		FROM prospect_owner_invites i JOIN workspaces w ON w.id=i.workspace_id
		WHERE i.token_hash=$1 AND i.claimed_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > $2 AND w.unclaimed`,
		hash, now).Scan(&i.ID, &i.Email, &i.ExpiresAt, &i.CreatedAt, &i.Workspace, &i.WorkspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnerInvite{}, ErrClaimInvalid
	}
	return i, err
}

// ClaimProspect makes userID the owner of the workspace the invitation is
// for, in one transaction: the invitation must be open and unexpired, the
// workspace unclaimed with no members, and the user signed up with the
// invited email, verified, and in no other business. The invitation is used
// up, the workspace stops being a prospect and gets a fresh trial, and
// nothing is published, enabled or deleted. Every attempt on a known
// invitation is recorded in prospect_audit, refusals included.
func ClaimProspect(ctx context.Context, pool *pgxpool.Pool, hash []byte, userID int, now time.Time) (int, error) {
	ws, inviteID, email, err := claimProspect(ctx, pool, hash, userID, now)
	if err != nil && ws > 0 {
		reason := err.Error()
		if _, aerr := pool.Exec(ctx, `
			INSERT INTO prospect_audit (workspace_id, admin_email, action, detail)
			VALUES ($1, $2, 'owner_claim_refused', jsonb_build_object('invite_id', $3::bigint, 'user_id', $4::bigint, 'reason', $5::text))`,
			ws, nonEmpty(email), inviteID, userID, reason); aerr != nil {
			return 0, errors.Join(err, aerr)
		}
	}
	return ws, err
}

func nonEmpty(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func claimProspect(ctx context.Context, pool *pgxpool.Pool, hash []byte, userID int, now time.Time) (ws, inviteID int, userEmail string, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, "", err
	}
	defer tx.Rollback(ctx)

	// Lock the workspace before its invitation, the same order as
	// CreateOwnerInvite, so a claim and a re-invite cannot deadlock.
	err = tx.QueryRow(ctx, `SELECT workspace_id FROM prospect_owner_invites WHERE token_hash=$1`, hash).Scan(&ws)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, "", ErrClaimInvalid
	}
	if err != nil {
		return 0, 0, "", err
	}
	var (
		unclaimed bool
		members   int
	)
	if err := tx.QueryRow(ctx, `
		SELECT w.unclaimed, (SELECT count(*) FROM workspace_members m WHERE m.workspace_id=w.id)
		FROM workspaces w WHERE w.id=$1 FOR UPDATE`, ws).Scan(&unclaimed, &members); err != nil {
		return 0, 0, "", err
	}
	var (
		email            string
		expires          time.Time
		claimed, revoked *time.Time
	)
	if err := tx.QueryRow(ctx, `
		SELECT id, email, expires_at, claimed_at, revoked_at
		FROM prospect_owner_invites WHERE token_hash=$1 FOR UPDATE`, hash).
		Scan(&inviteID, &email, &expires, &claimed, &revoked); err != nil {
		return 0, 0, "", err
	}

	var (
		verified *time.Time
		member   bool
	)
	err = tx.QueryRow(ctx, `
		SELECT u.email, u.email_verified_at, EXISTS (SELECT 1 FROM workspace_members m WHERE m.user_id=u.id)
		FROM users u WHERE u.id=$1 FOR UPDATE`, userID).Scan(&userEmail, &verified, &member)
	if errors.Is(err, pgx.ErrNoRows) {
		return ws, inviteID, "", ErrClaimWrongEmail
	}
	if err != nil {
		return 0, 0, "", err
	}
	switch {
	case !unclaimed || members > 0:
		return ws, inviteID, userEmail, ErrClaimAlreadyClaimed
	case claimed != nil || revoked != nil || !now.Before(expires):
		return ws, inviteID, userEmail, ErrClaimInvalid
	case userEmail != email:
		return ws, inviteID, userEmail, ErrClaimWrongEmail
	case verified == nil:
		return ws, inviteID, userEmail, ErrClaimUnverified
	case member:
		return ws, inviteID, userEmail, ErrClaimHasWorkspace
	}

	if err := bindAuditActor(ctx, tx, domain.AuditActor{UserID: userID}); err != nil {
		return 0, 0, "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE workspaces SET unclaimed=false, created_by=$2, updated_at=$3 WHERE id=$1`, ws, userID, now); err != nil {
		return 0, 0, "", fmt.Errorf("claim workspace: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1,$2,$3)`, ws, userID, domain.RoleOwner); err != nil {
		return 0, 0, "", fmt.Errorf("add owner: %w", err)
	}
	// The trial starts when the owner takes over, not when staff made the
	// draft. An existing row (should not happen) is kept.
	if _, err := tx.Exec(ctx, `
		INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at) VALUES ($1,$2,'trial',$3)
		ON CONFLICT (workspace_id) DO NOTHING`, ws, domain.SubTrialing, now.Add(domain.TrialLength)); err != nil {
		return 0, 0, "", fmt.Errorf("start trial: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE prospect_owner_invites SET claimed_at=$2, claimed_by=$3 WHERE id=$1`, inviteID, now, userID); err != nil {
		return 0, 0, "", fmt.Errorf("use invite: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO prospect_audit (workspace_id, admin_email, action, detail)
		VALUES ($1,$2,'owner_claimed', jsonb_build_object('invite_id', $3::bigint, 'user_id', $4::bigint))`,
		ws, userEmail, inviteID, userID); err != nil {
		return 0, 0, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, "", fmt.Errorf("commit claim: %w", err)
	}
	return ws, inviteID, userEmail, nil
}
