package aum

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// MaxGrant is the longest a specialist grant may last. A longer engagement
// needs a new grant, and so a fresh decision by the owner.
const MaxGrant = 30 * 24 * time.Hour

// Grant is an owner's consent for an Aum Influencer (stored as specialist,
// #1196), not a member, to run named Aum tools for a limited time (#643).
type Grant struct {
	ID           int64      `json:"id"`
	WorkspaceID  int        `json:"workspace_id"`
	SpecialistID int        `json:"specialist_id"`
	GrantedBy    int        `json:"granted_by"`
	Tools        []string   `json:"tools"`
	Consent      string     `json:"consent"`
	StartsAt     time.Time  `json:"starts_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
	RevokedBy    int        `json:"revoked_by,omitempty"`
}

// Live reports whether the grant allows use at now.
func (g Grant) Live(now time.Time) bool {
	return g.RevokedAt == nil && !now.Before(g.StartsAt) && now.Before(g.ExpiresAt)
}

// GrantAccess lets the business owner grant a specialist named tools.
// Only tools that accept specialists can be named, the owner's consent
// must be written out, and the grant lasts at most MaxGrant. Admins and
// members cannot grant, and a model never can: owner is the session's
// signed-in owner, checked again in the database.
func (e *Executor) GrantAccess(ctx context.Context, owner Actor, g Grant) (Grant, error) {
	now := e.now()
	owner, grant, err := e.member(ctx, owner, "", now)
	if err != nil {
		return Grant{}, err
	}
	if grant != 0 || owner.Role != domain.RoleOwner {
		return Grant{}, ErrDenied
	}
	g, err = e.checkGrant(owner.UserID, g, now)
	if err != nil {
		return Grant{}, err
	}
	return e.Store.GrantAccess(ctx, owner.WorkspaceID, owner.UserID, g)
}

// grantable checks tools are 1 to 32 different tools that accept Aum
// Influencers, and returns them sorted.
func (e *Executor) grantable(names []string) ([]string, error) {
	if len(names) == 0 || len(names) > 32 {
		return nil, fmt.Errorf("%w: name 1 to 32 tools", ErrBadGrant)
	}
	tools := slices.Clone(names)
	slices.Sort(tools)
	if len(slices.Compact(tools)) != len(names) {
		return nil, fmt.Errorf("%w: a tool is named twice", ErrBadGrant)
	}
	for _, name := range tools {
		t, ok := e.Tools.Lookup(name)
		if !ok || !t.Specialists {
			return nil, fmt.Errorf("%w: %q cannot be granted to an Aum Influencer", ErrBadGrant, name)
		}
	}
	return tools, nil
}

// checkGrant applies the rules every grant follows, whether it is given
// directly (GrantAccess) or by an accepted assignment (Assignments).
func (e *Executor) checkGrant(ownerID int, g Grant, now time.Time) (Grant, error) {
	if g.SpecialistID <= 0 || g.SpecialistID == ownerID {
		return Grant{}, fmt.Errorf("%w: choose someone other than yourself", ErrBadGrant)
	}
	tools, err := e.grantable(g.Tools)
	if err != nil {
		return Grant{}, err
	}
	consent := strings.TrimSpace(g.Consent)
	if n := utf8.RuneCountInString(consent); n < 10 || n > 1000 {
		return Grant{}, fmt.Errorf("%w: write what you agree to, in 10 to 1,000 characters", ErrBadGrant)
	}
	if g.StartsAt.IsZero() || g.StartsAt.Before(now) {
		g.StartsAt = now
	}
	if !g.ExpiresAt.After(g.StartsAt) || g.ExpiresAt.Sub(g.StartsAt) > MaxGrant {
		return Grant{}, fmt.Errorf("%w: end it after it starts and within 30 days", ErrBadGrant)
	}
	g.Tools, g.Consent = tools, consent
	return g, nil
}

// RevokeAccess ends a grant at once. Only the owner may revoke; revoking
// twice keeps the first revocation.
func (e *Executor) RevokeAccess(ctx context.Context, owner Actor, grantID int64) (Grant, error) {
	now := e.now()
	owner, grant, err := e.member(ctx, owner, "", now)
	if err != nil {
		return Grant{}, err
	}
	if grant != 0 || owner.Role != domain.RoleOwner {
		return Grant{}, ErrDenied
	}
	return e.Store.RevokeAccess(ctx, owner.WorkspaceID, owner.UserID, grantID, now)
}

// Grants lists the business's grants, newest first, for its owner.
func (e *Executor) Grants(ctx context.Context, owner Actor) ([]Grant, error) {
	owner, grant, err := e.member(ctx, owner, "", e.now())
	if err != nil {
		return nil, err
	}
	if grant != 0 || owner.Role != domain.RoleOwner {
		return nil, ErrDenied
	}
	return e.Store.Grants(ctx, owner.WorkspaceID)
}

const grantColumns = `id, workspace_id, specialist_id, COALESCE(granted_by, 0), tools, consent, starts_at, expires_at,
	revoked_at, COALESCE(revoked_by, 0)`

func scanGrant(row pgx.Row) (Grant, error) {
	var g Grant
	err := row.Scan(&g.ID, &g.WorkspaceID, &g.SpecialistID, &g.GrantedBy, &g.Tools, &g.Consent, &g.StartsAt, &g.ExpiresAt,
		&g.RevokedAt, &g.RevokedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	return g, err
}

// ownerLocked checks, inside tx, that userID is the workspace's owner, and
// holds that row until the transaction ends.
func ownerLocked(ctx context.Context, tx pgx.Tx, workspaceID, userID int) error {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
		workspaceID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && role != domain.RoleOwner) {
		return ErrDenied
	}
	return err
}

// Access implements Store.
func (s *PGStore) Access(ctx context.Context, workspaceID, userID int, tool string, now time.Time) (int64, error) {
	var id int64
	err := s.Pool.QueryRow(ctx, `SELECT id FROM aum_access_grants
		WHERE workspace_id = $1 AND specialist_id = $2 AND revoked_at IS NULL AND starts_at <= $3 AND expires_at > $3
		AND ($4 = '' OR $4 = ANY(tools))
		ORDER BY id DESC LIMIT 1`, workspaceID, userID, now, tool).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// Refused records, on the grant's audit trail, that userID was turned away
// from tool in the workspace because no live grant names it there (#914).
// It is written against the newest grant of theirs in that workspace that
// named tool, which by then is revoked or expired; with no such grant
// there is nothing to record. It never writes outside the workspace.
func (s *PGStore) Refused(ctx context.Context, workspaceID, userID int, tool string) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO aum_access_events (grant_id, workspace_id, actor_id, event, tool)
		SELECT id, workspace_id, specialist_id, 'refused', $3 FROM aum_access_grants
		WHERE workspace_id = $1 AND specialist_id = $2 AND $3 = ANY(tools)
		ORDER BY id DESC LIMIT 1`, workspaceID, userID, tool)
	return err
}

// GrantAccess implements Store.
func (s *PGStore) GrantAccess(ctx context.Context, workspaceID, ownerID int, g Grant) (Grant, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Grant{}, err
	}
	defer tx.Rollback(ctx)
	out, err := grantTx(ctx, tx, workspaceID, ownerID, g)
	if err != nil {
		return Grant{}, err
	}
	return out, tx.Commit(ctx)
}

// grantTx issues g inside tx and writes it to the grant's audit trail, if
// ownerID is the workspace's owner now and the specialist is not a member.
func grantTx(ctx context.Context, tx pgx.Tx, workspaceID, ownerID int, g Grant) (Grant, error) {
	if err := ownerLocked(ctx, tx, workspaceID, ownerID); err != nil {
		return Grant{}, err
	}
	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2)`,
		workspaceID, g.SpecialistID).Scan(&member); err != nil {
		return Grant{}, err
	}
	if member {
		return Grant{}, fmt.Errorf("%w: they are already on your team", ErrBadGrant)
	}
	out, err := scanGrant(tx.QueryRow(ctx, `INSERT INTO aum_access_grants
		(workspace_id, specialist_id, granted_by, tools, consent, starts_at, expires_at)
		SELECT $1, u.id, $3, $4, $5, $6, $7 FROM users u WHERE u.id = $2
		RETURNING `+grantColumns, workspaceID, g.SpecialistID, ownerID, g.Tools, g.Consent, g.StartsAt, g.ExpiresAt))
	if errors.Is(err, ErrNotFound) {
		return Grant{}, fmt.Errorf("%w: no such person", ErrBadGrant)
	}
	if err != nil {
		return Grant{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO aum_access_events (grant_id, workspace_id, actor_id, event, tool)
		VALUES ($1, $2, $3, 'granted', $4)`, out.ID, workspaceID, ownerID, strings.Join(out.Tools, ",")); err != nil {
		return Grant{}, err
	}
	return out, nil
}

// RevokeAccess implements Store. The UPDATE takes the grant's row lock, so
// it waits for runs starting under the grant and blocks new ones.
func (s *PGStore) RevokeAccess(ctx context.Context, workspaceID, ownerID int, grantID int64, now time.Time) (Grant, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Grant{}, err
	}
	defer tx.Rollback(ctx)
	if err := ownerLocked(ctx, tx, workspaceID, ownerID); err != nil {
		return Grant{}, err
	}
	g, err := revokeTx(ctx, tx, workspaceID, ownerID, grantID, now)
	if err != nil {
		return Grant{}, err
	}
	return g, tx.Commit(ctx)
}

// revokeTx revokes a grant inside tx and records who did it. The caller has
// checked that byID may: the owner, or the person giving up their own
// access. Revoking twice keeps the first revocation.
func revokeTx(ctx context.Context, tx pgx.Tx, workspaceID, byID int, grantID int64, now time.Time) (Grant, error) {
	g, err := scanGrant(tx.QueryRow(ctx, `UPDATE aum_access_grants SET revoked_at = $3, revoked_by = $4
		WHERE workspace_id = $1 AND id = $2 AND revoked_at IS NULL RETURNING `+grantColumns, workspaceID, grantID, now, byID))
	if errors.Is(err, ErrNotFound) {
		// Already revoked, or not this business's grant.
		return scanGrant(tx.QueryRow(ctx, `SELECT `+grantColumns+` FROM aum_access_grants WHERE workspace_id = $1 AND id = $2`,
			workspaceID, grantID))
	}
	if err != nil {
		return Grant{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO aum_access_events (grant_id, workspace_id, actor_id, event)
		VALUES ($1, $2, $3, 'revoked')`, g.ID, workspaceID, byID); err != nil {
		return Grant{}, err
	}
	return g, nil
}

// Grants implements Store.
func (s *PGStore) Grants(ctx context.Context, workspaceID int) ([]Grant, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+grantColumns+` FROM aum_access_grants WHERE workspace_id = $1 ORDER BY id DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Grant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// AccessEvents lists a grant's audit trail, oldest first, in one workspace.
func (s *PGStore) AccessEvents(ctx context.Context, workspaceID int, grantID int64) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT event || CASE WHEN tool <> '' THEN ':' || tool ELSE '' END FROM aum_access_events
		WHERE workspace_id = $1 AND grant_id = $2 ORDER BY id`, workspaceID, grantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
