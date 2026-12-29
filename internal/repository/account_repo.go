package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrWorkspaceExists is returned when a user who already belongs to a
// workspace tries to create another during onboarding.
var ErrWorkspaceExists = errors.New("user already has a workspace")

// LoginLinkLimits caps the sign-in links one user can be sent.
type LoginLinkLimits struct {
	Cooldown time.Duration // minimum gap after the newest unused link
	// MaxCooldown, when set, lets the gap grow: it doubles from Cooldown
	// with each link sent in the last 24 hours, up to MaxCooldown.
	MaxCooldown time.Duration
	PerHour     int // most links in any hour; 0 or less means no cap
	PerDay      int // most links in any 24 hours; 0 or less means no cap
}

// Gap is how long to wait after the newest unused link when recent links
// (that one included) were sent in the last 24 hours.
func (l LoginLinkLimits) Gap(recent int) time.Duration {
	gap := l.Cooldown
	for i := 1; i < recent && gap < l.MaxCooldown; i++ {
		gap *= 2
	}
	if l.MaxCooldown > 0 && gap > l.MaxCooldown {
		gap = l.MaxCooldown
	}
	return gap
}

// LoginLinkResult is what IssueLoginToken decided.
type LoginLinkResult int

const (
	// LoginLinkIssued: the link was stored and should be emailed.
	LoginLinkIssued LoginLinkResult = iota + 1
	// LoginLinkTooSoon: an unused, unexpired link was created within the
	// gap; nothing was stored.
	LoginLinkTooSoon
	// LoginLinkTooMany: the hourly or daily cap is reached; nothing was
	// stored.
	LoginLinkTooMany
)

// AccountRepository stores users, sign-in links, sessions and workspaces.
// Token arguments are always SHA-256 hashes, never the raw tokens.
type AccountRepository interface {
	// UpsertUser returns the user with this (already normalized) email,
	// creating it if needed.
	UpsertUser(ctx context.Context, email string) (domain.User, error)

	// IssueLoginToken stores a new sign-in link for the user unless the
	// limits say to wait. The check and the insert are one step per user:
	// requests for the same address that arrive together are handled one
	// after another, so they cannot each pass the check.
	IssueLoginToken(ctx context.Context, userID int, hash []byte, now, expires time.Time, limits LoginLinkLimits) (LoginLinkResult, error)
	// CreateLoginToken stores a sign-in link without checking any limit.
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

func (r *accountRepository) IssueLoginToken(ctx context.Context, userID int, hash []byte, now, expires time.Time, limits LoginLinkLimits) (LoginLinkResult, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("issue login token: %w", err)
	}
	defer tx.Rollback(ctx)

	// Hold the user row until the new link is committed. A second request
	// for the same person waits here and then counts the first one's link.
	// NO KEY UPDATE lets sign-ins for this user (which only reference the
	// row) carry on meanwhile.
	var locked int
	err = tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("lock user for login token: %w", err)
	}

	// The gap runs from the newest link that still works: once the person
	// has signed in (which ends all their links), they can ask again.
	var last *time.Time
	var hour, day int
	err = tx.QueryRow(ctx, `
		SELECT MAX(created_at) FILTER (WHERE used_at IS NULL AND expires_at > $4),
		       count(*) FILTER (WHERE created_at >= $2),
		       count(*)
		FROM login_tokens WHERE user_id = $1 AND created_at >= $3
	`, userID, now.Add(-time.Hour), now.Add(-24*time.Hour), now).Scan(&last, &hour, &day)
	if err != nil {
		return 0, fmt.Errorf("count login tokens: %w", err)
	}
	if last != nil && now.Sub(*last) < limits.Gap(day) {
		return LoginLinkTooSoon, nil
	}
	if (limits.PerHour > 0 && hour >= limits.PerHour) || (limits.PerDay > 0 && day >= limits.PerDay) {
		return LoginLinkTooMany, nil
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO login_tokens (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, hash, expires); err != nil {
		return 0, fmt.Errorf("create login token: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("issue login token: %w", err)
	}
	return LoginLinkIssued, nil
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
		wsCountry, wsCurrency               *string
		wsTaxName, wsTaxNumber              *string
		wsTaxRate                           *float64
		wsTaxIncl                           *bool
		wsPurchaseTax                       string
		wsAt                                *time.Time
		subStatus, subPlan                  *string
		subTrialEnds                        *time.Time
		pinned                              *int
		wsRequire2FA                        *bool
	)
	// A session stays with the business it first opened (#547): once
	// pinned, only that membership counts, and the session ends if the
	// membership is gone, rather than moving into another business.
	err := r.repos.DB.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.email_verified_at, u.created_at,
		       w.id, w.name, w.industry, w.team_size, w.state, w.time_zone, w.country, w.currency, w.tax_name, w.tax_number,
		       w.sales_tax_rate::float8, w.prices_include_tax, w.created_by, w.created_at,
		       COALESCE((SELECT f.purchase_tax FROM business_finance_settings f WHERE f.workspace_id = w.id), 'unset'),
		       COALESCE(w.role, ''), COALESCE(w.finance_settings, FALSE),
		       `+effectiveStatus("sub", "$2")+`, sub.plan,
		       -- A workspace with no subscription row (should not happen)
		       -- is treated as on a trial from when it was created.
		       COALESCE(sub.trial_ends_at, w.created_at + $3::interval),
		       s.workspace_id, w.require_two_factor,
		       s.second_factor_pending,
		       EXISTS (SELECT 1 FROM user_two_factor tf WHERE tf.user_id = u.id AND tf.enabled_at IS NOT NULL)
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN LATERAL (
			SELECT w.*, m.role, m.finance_settings FROM workspace_members m
			JOIN workspaces w ON w.id = m.workspace_id
			WHERE m.user_id = u.id AND (s.workspace_id IS NULL OR m.workspace_id = s.workspace_id)
			ORDER BY m.created_at, w.id
			LIMIT 1
		) w ON TRUE
		LEFT JOIN subscriptions sub ON sub.workspace_id = w.id
		WHERE s.token_hash = $1 AND s.expires_at > $2 AND (s.workspace_id IS NULL OR w.id IS NOT NULL)
	`, hash, now, domain.TrialLength).Scan(
		&a.User.ID, &a.User.Email, &a.User.FullName, &a.User.EmailVerifiedAt, &a.User.CreatedAt,
		&wsID, &wsName, &wsInd, &wsSize, &wsSt, &wsZone, &wsCountry, &wsCurrency, &wsTaxName, &wsTaxNumber, &wsTaxRate, &wsTaxIncl, &wsBy, &wsAt,
		&wsPurchaseTax, &a.Role, &a.FinanceAllowed,
		&subStatus, &subPlan, &subTrialEnds,
		&pinned, &wsRequire2FA,
		&a.SecondFactorPending, &a.TwoFactorOn,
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
			Country: *wsCountry, Currency: *wsCurrency, TaxName: *wsTaxName, TaxNumber: *wsTaxNumber,
			SaleTax:     domain.SaleTax{Rate: *wsTaxRate, Inclusive: *wsTaxIncl},
			PurchaseTax: wsPurchaseTax,
		}
		if wsRequire2FA != nil {
			ws.RequireTwoFactor = *wsRequire2FA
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
		if pinned == nil && !a.SecondFactorPending {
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

	if ws.Country == "" {
		ws.Country = currency.DefaultCountry
	}
	if ws.Currency == "" {
		// The country decides, so the two can't disagree by omission.
		country, ok := currency.LookupCountry(ws.Country)
		if !ok {
			return domain.Workspace{}, fmt.Errorf("insert workspace: no currency known for country %q", ws.Country)
		}
		ws.Currency = country.Currency
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO workspaces (name, industry, team_size, state, time_zone, created_by, country, currency)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, created_at
	`, ws.Name, ws.Industry, ws.TeamSize, ws.State, ws.TimeZone, userID, ws.Country, ws.Currency).Scan(&ws.ID, &ws.CreatedAt)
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

	if _, err := tx.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type, entry_path) VALUES ($1, 'workspace_created', (SELECT signup_entry FROM users WHERE id = $2)) ON CONFLICT (workspace_id, event_type) DO NOTHING`, ws.ID, userID); err != nil {
		return domain.Workspace{}, fmt.Errorf("record workspace conversion: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Workspace{}, fmt.Errorf("commit workspace: %w", err)
	}
	return ws, nil
}
