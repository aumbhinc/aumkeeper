package repository

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Delegated support access (#870). A claimed business's owner lets AumKeeper
// staff edit business info/hours ('info') and/or menu items ('catalog'), and
// prepare a website design draft ('design', #1403), for a limited time. Staff can never publish, change selling prices, switch the
// store on or create orders through it. 'routines' (#1683) lets staff enter
// the store's answers and times as estimates and prepare a set as drafts;
// only the owner confirms them and turns routines on (support_routines.go).

var ErrDelegationInvalid = errors.New("invalid delegation")

var delegationScopes = []string{"info", "catalog", "design", "routines"}

type Delegation struct {
	ID        int
	Scopes    []string
	GrantedAt time.Time
	ExpiresAt time.Time
}

func (d Delegation) Has(scope string) bool { return slices.Contains(d.Scopes, scope) }

type DelegatedAction struct {
	When   time.Time
	Admin  string
	Action string
	Detail string
}

type AdminDelegation struct {
	WorkspaceID int
	Name        string
	Scopes      []string
	ExpiresAt   time.Time
}

// lockEditable locks a workspace the admin tool may edit under scope: an
// unclaimed one, or a claimed one with an active, unexpired delegation that
// includes scope. It reports whether access came from a delegation. Revoking
// locks the same row, so revocation and expiry apply to the very next write.
func lockEditable(ctx context.Context, tx pgx.Tx, ws int, scope string) (delegated bool, err error) {
	var unclaimed bool
	if err := tx.QueryRow(ctx, "SELECT unclaimed FROM workspaces WHERE id=$1 FOR UPDATE", ws).Scan(&unclaimed); err != nil {
		return false, ErrNotProspect
	}
	if unclaimed {
		return false, nil
	}
	// Under READ COMMITTED the locking statement can have a snapshot from
	// before a concurrent revoke. Read the grant in a fresh statement after
	// acquiring the lock, using its start time rather than transaction time.
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM support_delegations
 WHERE workspace_id=$1 AND revoked_at IS NULL AND expires_at>statement_timestamp()
 AND $2 = ANY(scopes))`, ws, scope).Scan(&ok); err != nil {
		return false, err
	}
	if ok {
		return true, nil
	}
	return false, ErrNotProspect
}

// ProspectAccess says how the admin tool may view ws: unclaimed (everything)
// or the scopes of an active delegation. ErrNotProspect if neither.
func ProspectAccess(ctx context.Context, pool *pgxpool.Pool, ws int) (unclaimed bool, scopes []string, err error) {
	err = pool.QueryRow(ctx, `
		SELECT w.unclaimed, COALESCE((SELECT d.scopes FROM support_delegations d
			WHERE d.workspace_id=w.id AND d.revoked_at IS NULL AND d.expires_at>now()), '{}')
		FROM workspaces w WHERE w.id=$1`, ws).Scan(&unclaimed, &scopes)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !unclaimed && len(scopes) == 0) {
		return false, nil, ErrNotProspect
	}
	return unclaimed, scopes, err
}

// GrantDelegation lets the workspace's owner give support access, replacing
// any earlier grant. Only claimed workspaces, only by a member with role owner.
func GrantDelegation(ctx context.Context, pool *pgxpool.Pool, userID int, ownerEmail string, ws int, scopes []string, days int, now time.Time) error {
	if len(scopes) == 0 || (days != 7 && days != 30) {
		return ErrDelegationInvalid
	}
	for _, s := range scopes {
		if !slices.Contains(delegationScopes, s) {
			return ErrDelegationInvalid
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var unclaimed bool
	if err := tx.QueryRow(ctx, `SELECT unclaimed FROM workspaces WHERE id=$1 FOR UPDATE`, ws).Scan(&unclaimed); err != nil || unclaimed {
		return ErrNotProspect
	}
	var owner bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id=$1 AND user_id=$2 AND role='owner')`, ws, userID).Scan(&owner); err != nil || !owner {
		return ErrNotProspect
	}
	if _, err := tx.Exec(ctx, `UPDATE support_delegations SET revoked_at=$2, revoked_by_user_id=$3 WHERE workspace_id=$1 AND revoked_at IS NULL`, ws, now, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO support_delegations (workspace_id, scopes, granted_by_user_id, granted_at, expires_at) VALUES ($1,$2,$3,$4,$5)`,
		ws, scopes, userID, now, now.Add(time.Duration(days)*24*time.Hour)); err != nil {
		return err
	}
	if err := audit(ctx, tx, ws, ownerEmail, "delegation_granted", map[string]any{"scopes": scopes, "days": days}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RevokeDelegation ends the active grant at once. Owner only.
func RevokeDelegation(ctx context.Context, pool *pgxpool.Pool, userID int, ownerEmail string, ws int, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var owner bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id=$1 AND user_id=$2 AND role='owner')`, ws, userID).Scan(&owner); err != nil || !owner {
		return ErrNotProspect
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id=$1 FOR UPDATE`, ws); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE support_delegations SET revoked_at=$2, revoked_by_user_id=$3 WHERE workspace_id=$1 AND revoked_at IS NULL`, ws, now, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotProspect
	}
	if err := audit(ctx, tx, ws, ownerEmail, "delegation_revoked", map[string]any{}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ActiveDelegation is the workspace's current grant, if unexpired and not revoked.
func ActiveDelegation(ctx context.Context, pool *pgxpool.Pool, ws int, now time.Time) (*Delegation, error) {
	var d Delegation
	err := pool.QueryRow(ctx, `SELECT id, scopes, granted_at, expires_at FROM support_delegations
		WHERE workspace_id=$1 AND revoked_at IS NULL AND expires_at>$2`, ws, now).Scan(&d.ID, &d.Scopes, &d.GrantedAt, &d.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &d, err
}

// DelegatedActions lists what staff did under delegation, newest first.
func DelegatedActions(ctx context.Context, pool *pgxpool.Pool, ws, limit int) ([]DelegatedAction, error) {
	rows, err := pool.Query(ctx, `SELECT recorded_at, admin_email, action, detail::text FROM prospect_audit
		WHERE workspace_id=$1 AND (detail->>'delegated'='true' OR action IN ('delegation_granted','delegation_revoked','routines_estimates_confirmed'))
		ORDER BY id DESC LIMIT $2`, ws, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DelegatedAction, error) {
		var a DelegatedAction
		err := r.Scan(&a.When, &a.Admin, &a.Action, &a.Detail)
		a.Detail = strings.Trim(a.Detail, "{}")
		return a, err
	})
}

// AdminDelegations lists active delegations so staff can find them.
func AdminDelegations(ctx context.Context, pool *pgxpool.Pool) ([]AdminDelegation, error) {
	rows, err := pool.Query(ctx, `SELECT d.workspace_id, w.name, d.scopes, d.expires_at FROM support_delegations d
		JOIN workspaces w ON w.id=d.workspace_id WHERE d.revoked_at IS NULL AND d.expires_at>now() ORDER BY d.expires_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AdminDelegation, error) {
		var a AdminDelegation
		err := r.Scan(&a.WorkspaceID, &a.Name, &a.Scopes, &a.ExpiresAt)
		return a, err
	})
}
