package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrWorkspaceExists is returned when a user who already belongs to a
// workspace tries to create another during onboarding.
var ErrWorkspaceExists = errors.New("user already has a workspace")

// AccountRepository stores users, sign-in links, sessions and workspaces.
// Token arguments are always SHA-256 hashes, never the raw tokens.
type AccountRepository interface {
	// UpsertUser returns the user with this (already normalized) email,
	// creating it if needed.
	UpsertUser(ctx context.Context, email string) (domain.User, error)

	// LastLoginTokenAt returns when the newest sign-in link for the user
	// was created, or the zero time if there is none.
	LastLoginTokenAt(ctx context.Context, userID int) (time.Time, error)
	// LoginTokensSince counts sign-in links created for the user since t.
	LoginTokensSince(ctx context.Context, userID int, since time.Time) (int, error)
	CreateLoginToken(ctx context.Context, userID int, hash []byte, expires time.Time) error
	// DeleteLoginToken removes a link that was never delivered, so it
	// does not count toward the resend cooldown.
	DeleteLoginToken(ctx context.Context, hash []byte) error
	// ConsumeLoginToken marks an unused, unexpired link as used, marks the
	// user's email verified and returns the user. ErrNotFound otherwise.
	ConsumeLoginToken(ctx context.Context, hash []byte, now time.Time) (domain.User, error)
	// ConsumeLoginTokenAndCreateSession performs both writes atomically. A failed
	// session insert leaves the one-time link usable for a retry.
	ConsumeLoginTokenAndCreateSession(ctx context.Context, linkHash, sessionHash []byte, now, sessionExpires time.Time) (domain.User, error)

	CreateSession(ctx context.Context, userID int, hash []byte, expires time.Time) error
	// AccountBySession returns the session's user and workspace, or
	// ErrNotFound for an unknown or expired session.
	AccountBySession(ctx context.Context, hash []byte, now time.Time) (domain.Account, error)
	DeleteSession(ctx context.Context, hash []byte) error
	// ExtendSession moves an unexpired session's expiry to until, but only
	// if it currently expires before renewBefore. It reports whether it
	// changed anything.
	ExtendSession(ctx context.Context, hash []byte, now, renewBefore, until time.Time) (bool, error)

	// CreateWorkspace creates the workspace, makes the user its owner and
	// saves their name. ErrWorkspaceExists if they already have one.
	CreateWorkspace(ctx context.Context, userID int, fullName string, ws domain.Workspace) (domain.Workspace, error)
}

type accountRepository struct {
	repos *Repositories
}

func NewAccountRepository(r *Repositories) AccountRepository {
	return &accountRepository{repos: r}
}

func (r *accountRepository) UpsertUser(ctx context.Context, email string) (domain.User, error) {
	// The no-op update makes RETURNING work for an existing row too.
	var u domain.User
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO users (email) VALUES ($1)
		ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
		RETURNING id, email, full_name, email_verified_at, created_at
	`, email).Scan(&u.ID, &u.Email, &u.FullName, &u.EmailVerifiedAt, &u.CreatedAt)
	if err != nil {
		return domain.User{}, fmt.Errorf("upsert user: %w", err)
	}
	return u, nil
}

func (r *accountRepository) LastLoginTokenAt(ctx context.Context, userID int) (time.Time, error) {
	var t *time.Time
	err := r.repos.DB.QueryRow(ctx,
		`SELECT MAX(created_at) FROM login_tokens WHERE user_id = $1`, userID,
	).Scan(&t)
	if err != nil {
		return time.Time{}, fmt.Errorf("last login token: %w", err)
	}
	if t == nil {
		return time.Time{}, nil
	}
	return *t, nil
}

func (r *accountRepository) LoginTokensSince(ctx context.Context, userID int, since time.Time) (int, error) {
	var n int
	err := r.repos.DB.QueryRow(ctx,
		`SELECT count(*) FROM login_tokens WHERE user_id = $1 AND created_at >= $2`, userID, since,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count login tokens: %w", err)
	}
	return n, nil
}

func (r *accountRepository) ExtendSession(ctx context.Context, hash []byte, now, renewBefore, until time.Time) (bool, error) {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE sessions SET expires_at = $4
		WHERE token_hash = $1 AND expires_at > $2 AND expires_at < $3`,
		hash, now, renewBefore, until)
	if err != nil {
		return false, fmt.Errorf("extend session: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (r *accountRepository) CreateLoginToken(ctx context.Context, userID int, hash []byte, expires time.Time) error {
	_, err := r.repos.DB.Exec(ctx,
		`INSERT INTO login_tokens (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, hash, expires)
	if err != nil {
		return fmt.Errorf("create login token: %w", err)
	}
	return nil
}

func (r *accountRepository) DeleteLoginToken(ctx context.Context, hash []byte) error {
	if _, err := r.repos.DB.Exec(ctx, `DELETE FROM login_tokens WHERE token_hash = $1`, hash); err != nil {
		return fmt.Errorf("delete login token: %w", err)
	}
	return nil
}

func (r *accountRepository) ConsumeLoginToken(ctx context.Context, hash []byte, now time.Time) (domain.User, error) {
	var u domain.User
	err := r.repos.DB.QueryRow(ctx, `
		WITH used AS (
			UPDATE login_tokens SET used_at = $2
			WHERE token_hash = $1 AND used_at IS NULL AND expires_at > $2
			RETURNING user_id
		)
		UPDATE users SET
			email_verified_at = COALESCE(email_verified_at, $2),
			updated_at = NOW()
		FROM used WHERE users.id = used.user_id
		RETURNING users.id, users.email, users.full_name, users.email_verified_at, users.created_at
	`, hash, now).Scan(&u.ID, &u.Email, &u.FullName, &u.EmailVerifiedAt, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("consume login token: %w", err)
	}
	return u, nil
}

// ConsumeLoginTokenAndCreateSession ensures an unusable session cannot burn a login link.
// A successful sign-in also ends the user's other unused links.
// The data-modifying CTEs belong to one PostgreSQL statement: either the link
// consumption, email verification and session insertion all succeed, or none do.
func (r *accountRepository) ConsumeLoginTokenAndCreateSession(ctx context.Context, linkHash, sessionHash []byte, now, sessionExpires time.Time) (domain.User, error) {
	var u domain.User
	err := r.repos.DB.QueryRow(ctx, `
		WITH used AS (
			UPDATE login_tokens SET used_at = $3
			WHERE token_hash = $1 AND used_at IS NULL AND expires_at > $3
			RETURNING user_id
		), verified AS (
			UPDATE users SET email_verified_at = COALESCE(email_verified_at, $3),
				updated_at = NOW()
			WHERE users.id IN (SELECT user_id FROM used)
			RETURNING id, email, full_name, email_verified_at, created_at
		), issued AS (
			INSERT INTO sessions (user_id, token_hash, expires_at)
			SELECT id, $2, $4 FROM verified
			RETURNING user_id
		), others AS (
			-- Signing in ends the person's other unused links, so an
			-- older email that was forwarded or leaked can't be used later.
			UPDATE login_tokens SET used_at = $3
			WHERE user_id IN (SELECT user_id FROM issued)
			  AND used_at IS NULL AND token_hash <> $1
		)
		SELECT v.id, v.email, v.full_name, v.email_verified_at, v.created_at
		FROM verified v JOIN issued s ON s.user_id = v.id
	`, linkHash, sessionHash, now, sessionExpires).Scan(
		&u.ID, &u.Email, &u.FullName, &u.EmailVerifiedAt, &u.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("atomic sign-in: %w", err)
	}
	return u, nil
}

func (r *accountRepository) CreateSession(ctx context.Context, userID int, hash []byte, expires time.Time) error {
	_, err := r.repos.DB.Exec(ctx,
		`INSERT INTO sessions (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, hash, expires)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

func (r *accountRepository) AccountBySession(ctx context.Context, hash []byte, now time.Time) (domain.Account, error) {
	var (
		a                                   domain.Account
		wsID, wsBy                          *int
		wsName, wsInd, wsSize, wsSt, wsZone *string
		wsAt                                *time.Time
		subStatus, subPlan                  *string
		subTrialEnds                        *time.Time
		pinned                              *int
	)
	// A session stays with the business it first opened (#547): once
	// pinned, only that membership counts, and the session ends if the
	// membership is gone, rather than moving into another business.
	err := r.repos.DB.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.email_verified_at, u.created_at,
		       w.id, w.name, w.industry, w.team_size, w.state, w.time_zone, w.created_by, w.created_at,
		       COALESCE(w.role, ''),
		       `+effectiveStatus("sub", "$2")+`, sub.plan,
		       -- A workspace with no subscription row (should not happen)
		       -- is treated as on a trial from when it was created.
		       COALESCE(sub.trial_ends_at, w.created_at + $3::interval),
		       s.workspace_id
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN LATERAL (
			SELECT w.*, m.role FROM workspace_members m
			JOIN workspaces w ON w.id = m.workspace_id
			WHERE m.user_id = u.id AND (s.workspace_id IS NULL OR m.workspace_id = s.workspace_id)
			ORDER BY m.created_at, w.id
			LIMIT 1
		) w ON TRUE
		LEFT JOIN subscriptions sub ON sub.workspace_id = w.id
		WHERE s.token_hash = $1 AND s.expires_at > $2 AND (s.workspace_id IS NULL OR w.id IS NOT NULL)
	`, hash, now, domain.TrialLength).Scan(
		&a.User.ID, &a.User.Email, &a.User.FullName, &a.User.EmailVerifiedAt, &a.User.CreatedAt,
		&wsID, &wsName, &wsInd, &wsSize, &wsSt, &wsZone, &wsBy, &wsAt,
		&a.Role,
		&subStatus, &subPlan, &subTrialEnds,
		&pinned,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Account{}, ErrNotFound
	}
	if err != nil {
		return domain.Account{}, fmt.Errorf("account by session: %w", err)
	}
	if wsID != nil {
		ws := domain.Workspace{
			ID: *wsID, Name: *wsName, Industry: *wsInd, TeamSize: *wsSize,
			State: *wsSt, TimeZone: *wsZone, CreatedAt: *wsAt,
		}
		if wsBy != nil {
			ws.CreatedBy = *wsBy
		}
		ws.Subscription = domain.Subscription{Status: domain.SubTrialing, Plan: "trial"}
		if subStatus != nil {
			ws.Subscription.Status, ws.Subscription.Plan = *subStatus, *subPlan
		}
		if subTrialEnds != nil {
			ws.Subscription.TrialEndsAt = *subTrialEnds
		}
		a.Workspace = &ws
		if pinned == nil {
			// First use with a business: pin it. A failed write only means
			// it is pinned on the next request instead, so it doesn't fail
			// this one.
			_, _ = r.repos.DB.Exec(ctx, `UPDATE sessions SET workspace_id = $2 WHERE token_hash = $1 AND workspace_id IS NULL`, hash, ws.ID)
		}
	}
	return a, nil
}

func (r *accountRepository) DeleteSession(ctx context.Context, hash []byte) error {
	if _, err := r.repos.DB.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hash); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (r *accountRepository) CreateWorkspace(ctx context.Context, userID int, fullName string, ws domain.Workspace) (domain.Workspace, error) {
	ctx = domain.WithAuditActor(ctx, domain.AuditActor{UserID: userID})
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Workspace{}, err
	}
	defer tx.Rollback(ctx)

	// Lock the user row so two submits of the form cannot both create a
	// workspace.
	var exists bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM workspace_members WHERE user_id = u.id)
		FROM users u WHERE u.id = $1 FOR UPDATE
	`, userID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Workspace{}, ErrNotFound
	}
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("lock user: %w", err)
	}
	if exists {
		return domain.Workspace{}, ErrWorkspaceExists
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO workspaces (name, industry, team_size, state, created_by)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at
	`, ws.Name, ws.Industry, ws.TeamSize, ws.State, userID).Scan(&ws.ID, &ws.CreatedAt)
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("insert workspace: %w", err)
	}
	ws.CreatedBy = userID

	if _, err := tx.Exec(ctx,
		`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`,
		ws.ID, userID); err != nil {
		return domain.Workspace{}, fmt.Errorf("insert owner: %w", err)
	}
	// Every new workspace starts on a free trial.
	ws.Subscription = domain.Subscription{
		Status: domain.SubTrialing, Plan: "trial",
		TrialEndsAt: ws.CreatedAt.Add(domain.TrialLength),
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at) VALUES ($1, $2, $3, $4)`,
		ws.ID, ws.Subscription.Status, ws.Subscription.Plan, ws.Subscription.TrialEndsAt); err != nil {
		return domain.Workspace{}, fmt.Errorf("insert subscription: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET full_name = $2, updated_at = NOW() WHERE id = $1`,
		userID, fullName); err != nil {
		return domain.Workspace{}, fmt.Errorf("update user name: %w", err)
	}

	if _, err := tx.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type) VALUES ($1, 'workspace_created') ON CONFLICT (workspace_id, event_type) DO NOTHING`, ws.ID); err != nil {
		return domain.Workspace{}, fmt.Errorf("record workspace conversion: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Workspace{}, fmt.Errorf("commit workspace: %w", err)
	}
	return ws, nil
}
