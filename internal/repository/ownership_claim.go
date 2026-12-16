package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Owner claims (#869): an admin emails a one-time link that turns an
// unclaimed prospect workspace into the recipient's business. The token is
// never stored (only its SHA-256) and never shown to the admin.

// ErrClaimInvalid covers unknown, expired, used and revoked claims alike.
var ErrClaimInvalid = errors.New("claim invalid")

type OwnerClaimStatus struct {
	ID                               int
	Email                            string
	CreatedAt, ExpiresAt             time.Time
	Open, Accepted, Revoked, Expired bool
}

// CreateOwnerClaim stores a new open claim and revokes the workspace's
// previous open one. ErrNotProspect if the workspace is not unclaimed;
// ErrAlreadyMember if the email already belongs to a workspace.
func CreateOwnerClaim(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, email string, hash []byte, now, expires time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockProspect(ctx, tx, ws); err != nil {
		return 0, err
	}
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members m JOIN users u ON u.id=m.user_id WHERE u.email=$1)`, email).Scan(&has); err != nil {
		return 0, err
	}
	if has {
		return 0, ErrAlreadyMember
	}
	if _, err := tx.Exec(ctx, `UPDATE ownership_claims SET revoked_at=$2 WHERE workspace_id=$1 AND accepted_at IS NULL AND revoked_at IS NULL`, ws, now); err != nil {
		return 0, err
	}
	var id int
	if err := tx.QueryRow(ctx, `
		INSERT INTO ownership_claims (workspace_id, email, token_hash, created_by_admin_email, expires_at)
		VALUES ($1,$2,$3,$4,$5) RETURNING id`, ws, email, hash, strings.ToLower(strings.TrimSpace(admin)), expires).Scan(&id); err != nil {
		return 0, err
	}
	if err := audit(ctx, tx, ws, admin, "claim_invite", map[string]any{"claim_id": id, "email": email}); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// RevokeOwnerClaim revokes the workspace's open claim (or one by id).
func RevokeOwnerClaim(ctx context.Context, pool *pgxpool.Pool, admin string, ws, claim int, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockProspect(ctx, tx, ws); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE ownership_claims SET revoked_at=$3 WHERE workspace_id=$1 AND ($2=0 OR id=$2) AND accepted_at IS NULL AND revoked_at IS NULL`, ws, claim, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotProspect
	}
	if err := audit(ctx, tx, ws, admin, "claim_revoke", map[string]any{}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// OwnerClaimStatuses lists claims for the admin page: status only.
func OwnerClaimStatuses(ctx context.Context, pool *pgxpool.Pool, ws int, now time.Time) ([]OwnerClaimStatus, error) {
	rows, err := pool.Query(ctx, `SELECT id, email, created_at, expires_at, accepted_at IS NOT NULL, revoked_at IS NOT NULL
		FROM ownership_claims WHERE workspace_id=$1 ORDER BY id DESC LIMIT 10`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OwnerClaimStatus, error) {
		var c OwnerClaimStatus
		err := r.Scan(&c.ID, &c.Email, &c.CreatedAt, &c.ExpiresAt, &c.Accepted, &c.Revoked)
		c.Expired = !c.Accepted && !c.Revoked && !c.ExpiresAt.After(now)
		c.Open = !c.Accepted && !c.Revoked && !c.Expired
		return c, err
	})
}

// OwnerClaimDetails returns the business name for an open claim.
func OwnerClaimDetails(ctx context.Context, pool *pgxpool.Pool, hash []byte, now time.Time) (string, error) {
	var name string
	err := pool.QueryRow(ctx, `
		SELECT w.name FROM ownership_claims c JOIN workspaces w ON w.id=c.workspace_id
		WHERE c.token_hash=$1 AND c.accepted_at IS NULL AND c.revoked_at IS NULL AND c.expires_at>$2 AND w.unclaimed`, hash, now).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrClaimInvalid
	}
	return name, err
}

// AcceptOwnerClaim is the atomic ownership transfer. In one transaction it
// locks the claim and the workspace, creates or verifies the user, makes
// them the owner and consumes the claim. Any failure changes nothing.
func AcceptOwnerClaim(ctx context.Context, pool *pgxpool.Pool, hash []byte, now time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var claimID, ws int
	var email string
	err = tx.QueryRow(ctx, `
		SELECT id, workspace_id, email FROM ownership_claims
		WHERE token_hash=$1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at>$2
		FOR UPDATE`, hash, now).Scan(&claimID, &ws, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrClaimInvalid
	}
	if err != nil {
		return 0, err
	}
	var unclaimed bool
	if err := tx.QueryRow(ctx, `SELECT unclaimed FROM workspaces WHERE id=$1 FOR UPDATE`, ws).Scan(&unclaimed); err != nil || !unclaimed {
		return 0, ErrClaimInvalid
	}
	var userID int
	if err := tx.QueryRow(ctx, `
		INSERT INTO users (email, email_verified_at) VALUES ($1,$2)
		ON CONFLICT (email) DO UPDATE SET email_verified_at=COALESCE(users.email_verified_at, EXCLUDED.email_verified_at), updated_at=NOW()
		RETURNING id`, email, now).Scan(&userID); err != nil {
		return 0, err
	}
	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE user_id=u.id) FROM users u WHERE u.id=$1 FOR UPDATE`, userID).Scan(&member); err != nil {
		return 0, err
	}
	if member {
		return 0, ErrAlreadyMember
	}
	if err := bindAuditActor(ctx, tx, domain.AuditActor{UserID: userID}); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE workspaces SET unclaimed=false, created_by=$2 WHERE id=$1`, ws, userID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1,$2,'owner')`, ws, userID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at) VALUES ($1,'trialing','trial',$2)
		ON CONFLICT (workspace_id) DO NOTHING`, ws, now.Add(domain.TrialLength)); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE ownership_claims SET accepted_at=$2, accepted_user_id=$3 WHERE id=$1`, claimID, now, userID); err != nil {
		return 0, err
	}
	if err := audit(ctx, tx, ws, email, "claimed", map[string]any{"claim_id": claimID, "user_id": userID}); err != nil {
		return 0, err
	}
	return userID, tx.Commit(ctx)
}
