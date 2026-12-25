package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrAlreadyMember is returned when the invited email already belongs to a
// workspace (people belong to one workspace for now).
var ErrAlreadyMember = errors.New("already a member of a workspace")

// TeamRepository stores workspace members and invitations. Token arguments
// are SHA-256 hashes, never raw tokens.
type TeamRepository interface {
	Members(ctx context.Context, workspaceID int) ([]domain.Member, error)
	// PendingInvites lists unaccepted, unexpired invitations.
	PendingInvites(ctx context.Context, workspaceID int, now time.Time) ([]domain.Invitation, error)
	// CountPendingInvites counts unaccepted, unexpired invitations.
	CountPendingInvites(ctx context.Context, workspaceID int, now time.Time) (int, error)
	// EmailHasWorkspace reports whether a user with this email belongs to
	// any workspace.
	EmailHasWorkspace(ctx context.Context, email string) (bool, error)
	// CreateInvite replaces any open invitation for the same email in the
	// workspace with a new one.
	CreateInvite(ctx context.Context, inv domain.Invitation, invitedBy int, hash []byte) (domain.Invitation, error)
	// RevokeInvite deletes an open invitation. If onlyRole is set, only an
	// invitation with that role is deleted. ErrNotFound if there is none.
	RevokeInvite(ctx context.Context, workspaceID, inviteID int, onlyRole string) error
	// InviteByToken returns an open, unexpired invitation and its
	// workspace's name. ErrNotFound otherwise.
	InviteByToken(ctx context.Context, hash []byte, now time.Time) (domain.Invitation, string, error)
	// AcceptInvite uses an open invitation: it creates or finds the user
	// for the invited email, marks the email verified and adds them to the
	// workspace. ErrNotFound for an unknown, used or expired invitation;
	// ErrAlreadyMember if that user already belongs to a workspace.
	AcceptInvite(ctx context.Context, hash []byte, now time.Time) (userID int, err error)
	// RemoveMember takes someone out of the workspace, ends their sessions
	// there (not those pinned to another business they belong to) and
	// cancels the open invitations they sent. SetMemberRole changes their
	// role, cancelling those invitations if they stop being an admin.
	// Both check actorID's current role: owners manage admins, members and
	// accountants, admins only remove members. ErrNotFound if userID is not a member;
	// ErrNotAllowed if actorID may not make the change.
	RemoveMember(ctx context.Context, workspaceID, actorID, userID int) error
	SetMemberRole(ctx context.Context, workspaceID, actorID, userID int, role string) error
}

// ErrNotAllowed is returned when someone's role does not permit changing
// another member.
var ErrNotAllowed = errors.New("not allowed to change this member")

type teamRepository struct {
	repos *Repositories
}

func NewTeamRepository(r *Repositories) TeamRepository {
	return &teamRepository{repos: r}
}

func (r *teamRepository) Members(ctx context.Context, workspaceID int) ([]domain.Member, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT u.id, u.email, u.full_name, m.role, m.created_at
		FROM workspace_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 WHEN 'accountant' THEN 3 ELSE 2 END,
		         m.created_at, u.id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("members: %w", err)
	}
	defer rows.Close()
	var out []domain.Member
	for rows.Next() {
		var m domain.Member
		if err := rows.Scan(&m.UserID, &m.Email, &m.FullName, &m.Role, &m.JoinedAt); err != nil {
			return nil, fmt.Errorf("scan member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *teamRepository) PendingInvites(ctx context.Context, workspaceID int, now time.Time) ([]domain.Invitation, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT i.id, i.workspace_id, i.email, i.role,
		       COALESCE(NULLIF(u.full_name, ''), u.email, ''), i.expires_at, i.created_at
		FROM invitations i
		LEFT JOIN users u ON u.id = i.invited_by
		WHERE i.workspace_id = $1 AND i.accepted_at IS NULL AND i.expires_at > $2
		ORDER BY i.created_at DESC, i.id DESC
	`, workspaceID, now)
	if err != nil {
		return nil, fmt.Errorf("pending invites: %w", err)
	}
	defer rows.Close()
	var out []domain.Invitation
	for rows.Next() {
		var i domain.Invitation
		if err := rows.Scan(&i.ID, &i.WorkspaceID, &i.Email, &i.Role, &i.InvitedBy, &i.ExpiresAt, &i.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan invite: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (r *teamRepository) CountPendingInvites(ctx context.Context, workspaceID int, now time.Time) (int, error) {
	var n int
	err := r.repos.DB.QueryRow(ctx, `
		SELECT count(*) FROM invitations
		WHERE workspace_id = $1 AND accepted_at IS NULL AND expires_at > $2
	`, workspaceID, now).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count invites: %w", err)
	}
	return n, nil
}

func (r *teamRepository) EmailHasWorkspace(ctx context.Context, email string) (bool, error) {
	var ok bool
	err := r.repos.DB.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u JOIN workspace_members m ON m.user_id = u.id
			WHERE u.email = $1
		)
	`, email).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("email has workspace: %w", err)
	}
	return ok, nil
}

// InviteRepeatWindow is how long the same invitation, sent again, counts as
// a double tap or a retry (#1519).
const InviteRepeatWindow = time.Minute

func (r *teamRepository) CreateInvite(ctx context.Context, inv domain.Invitation, invitedBy int, hash []byte) (domain.Invitation, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Invitation{}, err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		DELETE FROM invitations
		WHERE workspace_id = $1 AND email = $2 AND accepted_at IS NULL
		  AND NOT (role = $3 AND created_at > NOW() - $4::interval)
	`, inv.WorkspaceID, inv.Email, inv.Role, InviteRepeatWindow); err != nil {
		return domain.Invitation{}, fmt.Errorf("replace invite: %w", err)
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO invitations (workspace_id, email, role, invited_by, token_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at
	`, inv.WorkspaceID, inv.Email, inv.Role, invitedBy, hash, inv.ExpiresAt).Scan(&inv.ID, &inv.CreatedAt)
	// The open invitation that is left is this one, sent moments ago, or
	// being sent by a second tap at the same time.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.Invitation{}, ErrDuplicate
	}
	if err != nil {
		return domain.Invitation{}, fmt.Errorf("insert invite: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Invitation{}, fmt.Errorf("commit invite: %w", err)
	}
	return inv, nil
}

func (r *teamRepository) RevokeInvite(ctx context.Context, workspaceID, inviteID int, onlyRole string) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		DELETE FROM invitations
		WHERE id = $1 AND workspace_id = $2 AND accepted_at IS NULL
		  AND ($3 = '' OR role = $3)
	`, inviteID, workspaceID, onlyRole)
	if err != nil {
		return fmt.Errorf("revoke invite: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func (r *teamRepository) InviteByToken(ctx context.Context, hash []byte, now time.Time) (domain.Invitation, string, error) {
	var (
		i         domain.Invitation
		workspace string
	)
	err := r.repos.DB.QueryRow(ctx, `
		SELECT i.id, i.workspace_id, i.email, i.role,
		       COALESCE(NULLIF(u.full_name, ''), u.email, ''), i.expires_at, i.created_at, w.name
		FROM invitations i
		JOIN workspaces w ON w.id = i.workspace_id
		LEFT JOIN users u ON u.id = i.invited_by
		WHERE i.token_hash = $1 AND i.accepted_at IS NULL AND i.expires_at > $2
	`, hash, now).Scan(&i.ID, &i.WorkspaceID, &i.Email, &i.Role, &i.InvitedBy, &i.ExpiresAt, &i.CreatedAt, &workspace)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Invitation{}, "", ErrNotFound
	}
	if err != nil {
		return domain.Invitation{}, "", fmt.Errorf("invite by token: %w", err)
	}
	return i, workspace, nil
}

func (r *teamRepository) AcceptInvite(ctx context.Context, hash []byte, now time.Time) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var (
		inviteID, workspaceID int
		email, role           string
	)
	err = tx.QueryRow(ctx, `
		SELECT id, workspace_id, email, role FROM invitations
		WHERE token_hash = $1 AND accepted_at IS NULL AND expires_at > $2
		FOR UPDATE
	`, hash, now).Scan(&inviteID, &workspaceID, &email, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("lock invite: %w", err)
	}

	var userID int
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, email_verified_at) VALUES ($1, $2)
		ON CONFLICT (email) DO UPDATE SET
			email_verified_at = COALESCE(users.email_verified_at, EXCLUDED.email_verified_at),
			updated_at = NOW()
		RETURNING id
	`, email, now).Scan(&userID)
	if err != nil {
		return 0, fmt.Errorf("upsert invited user: %w", err)
	}

	// Lock the user so this cannot race with onboarding creating a
	// workspace for them.
	var member bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM workspace_members WHERE user_id = u.id)
		FROM users u WHERE u.id = $1 FOR UPDATE
	`, userID).Scan(&member)
	if err != nil {
		return 0, fmt.Errorf("lock invited user: %w", err)
	}
	if member {
		return 0, ErrAlreadyMember
	}

	if err := bindAuditActor(ctx, tx, domain.AuditActor{UserID: userID}); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)
	`, workspaceID, userID, role); err != nil {
		return 0, fmt.Errorf("add member: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE invitations SET accepted_at = $2 WHERE id = $1`, inviteID, now); err != nil {
		return 0, fmt.Errorf("mark invite accepted: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit accept: %w", err)
	}
	return userID, nil
}

// lockMembers locks the actor's and target's memberships and returns their
// roles, so a change cannot rest on a role that is being taken away.
func lockMembers(ctx context.Context, tx pgx.Tx, workspaceID, actorID, userID int) (actor, target string, err error) {
	rows, err := tx.Query(ctx, `
		SELECT user_id, role FROM workspace_members
		WHERE workspace_id = $1 AND user_id IN ($2, $3)
		ORDER BY user_id
		FOR UPDATE
	`, workspaceID, actorID, userID)
	if err != nil {
		return "", "", fmt.Errorf("lock members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var role string
		if err := rows.Scan(&id, &role); err != nil {
			return "", "", fmt.Errorf("scan member: %w", err)
		}
		if id == actorID {
			actor = role
		}
		if id == userID {
			target = role
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", fmt.Errorf("lock members: %w", err)
	}
	if target == "" {
		return "", "", ErrNotFound
	}
	return actor, target, nil
}

func cancelInvitesFrom(ctx context.Context, tx pgx.Tx, workspaceID, userID int) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM invitations
		WHERE workspace_id = $1 AND invited_by = $2 AND accepted_at IS NULL
	`, workspaceID, userID); err != nil {
		return fmt.Errorf("cancel member's invites: %w", err)
	}
	return nil
}

func (r *teamRepository) RemoveMember(ctx context.Context, workspaceID, actorID, userID int) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	actor, target, err := lockMembers(ctx, tx, workspaceID, actorID, userID)
	if err != nil {
		return err
	}
	allowed := actorID != userID && target != domain.RoleOwner &&
		(actor == domain.RoleOwner || (actor == domain.RoleAdmin && target == domain.RoleMember))
	if !allowed {
		return ErrNotAllowed
	}
	if err := endFinanceAccess(ctx, tx, workspaceID, actorID, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2
	`, workspaceID, userID); err != nil {
		return fmt.Errorf("remove member: %w", err)
	}
	if err := cancelInvitesFrom(ctx, tx, workspaceID, userID); err != nil {
		return err
	}
	// End the sessions open on this business, and any not yet pinned to
	// one, which could otherwise still open it (#547). Sessions pinned to
	// another business the person belongs to are left alone (#541).
	if _, err := tx.Exec(ctx, `
		DELETE FROM sessions
		WHERE user_id = $1 AND (workspace_id = $2 OR workspace_id IS NULL)
	`, userID, workspaceID); err != nil {
		return fmt.Errorf("sign out removed member: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *teamRepository) SetMemberRole(ctx context.Context, workspaceID, actorID, userID int, role string) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	actor, target, err := lockMembers(ctx, tx, workspaceID, actorID, userID)
	if err != nil {
		return err
	}
	if actor != domain.RoleOwner || target == domain.RoleOwner {
		return ErrNotAllowed
	}
	if _, err := tx.Exec(ctx, `
		UPDATE workspace_members SET role = $3 WHERE workspace_id = $1 AND user_id = $2
	`, workspaceID, userID, role); err != nil {
		return fmt.Errorf("set member role: %w", err)
	}
	if role != target {
		// What an owner allowed their accountant doesn't follow them into
		// another role, or the other way round.
		if err := endFinanceAccess(ctx, tx, workspaceID, actorID, userID); err != nil {
			return err
		}
	}
	if role != domain.RoleAdmin {
		if err := cancelInvitesFrom(ctx, tx, workspaceID, userID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
