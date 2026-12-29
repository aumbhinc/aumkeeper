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

// ErrPINTaken means another staff member in the business has that PIN.
var ErrPINTaken = errors.New("pin already in use")

// StoreRepository stores store devices, staff PINs and PIN sessions.
type StoreRepository interface {
	// PINStaff lists active staff with whether each has a PIN.
	PINStaff(ctx context.Context, workspaceID int) ([]domain.StorePINStaff, error)
	// SetPIN sets (lookup non-nil) or clears a staff member's PIN.
	// ErrPINTaken if another staff member has it; ErrNotFound.
	SetPIN(ctx context.Context, workspaceID, staffID int, lookup []byte) error
	// CheckPIN reports whether lookup is staffID's current PIN.
	CheckPIN(ctx context.Context, workspaceID, staffID int, lookup []byte) (bool, error)

	CreateDevice(ctx context.Context, workspaceID, userID int, name string, tokenHash []byte) (int, error)
	Devices(ctx context.Context, workspaceID int) ([]domain.StoreDevice, error)
	RevokeDevice(ctx context.Context, workspaceID, id int) error
	// DeviceByToken returns a device that has not been revoked.
	DeviceByToken(ctx context.Context, tokenHash []byte) (domain.StoreDevice, string, error)

	// SignIn finds the active staff member with lookup on the device's
	// business and opens a session. On a wrong PIN it counts the failure
	// and, at maxFails in a row, pauses the device until now+lockFor.
	// It returns the staff ID (0 for a wrong PIN) and the device's
	// locked_until when PIN entry is paused.
	SignIn(ctx context.Context, deviceID int, lookup, sessionHash []byte, now time.Time, idle, maxLife time.Duration, maxFails int, lockFor time.Duration) (staffID int, firstName string, lockedUntil *time.Time, err error)
	// AccountBySession returns the store account for a live session and
	// extends its idle timeout. ErrNotFound when signed out or expired.
	AccountBySession(ctx context.Context, sessionHash []byte, now time.Time, idle time.Duration) (domain.Account, error)
	DeleteSession(ctx context.Context, sessionHash []byte) error
}

type storeRepository struct{ repos *Repositories }

func NewStoreRepository(repos *Repositories) StoreRepository { return &storeRepository{repos: repos} }

func (r *storeRepository) PINStaff(ctx context.Context, workspaceID int) ([]domain.StorePINStaff, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, trim(first_name || ' ' || last_name), pin_lookup IS NOT NULL
		FROM staff WHERE workspace_id = $1 AND status = 'active'
		ORDER BY lower(first_name), lower(last_name), id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list staff pins: %w", err)
	}
	defer rows.Close()
	var out []domain.StorePINStaff
	for rows.Next() {
		var s domain.StorePINStaff
		if err := rows.Scan(&s.ID, &s.Name, &s.HasPIN); err != nil {
			return nil, fmt.Errorf("scan staff pin: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *storeRepository) SetPIN(ctx context.Context, workspaceID, staffID int, lookup []byte) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE staff SET pin_lookup = $3, pin_set_at = CASE WHEN $3::bytea IS NULL THEN NULL ELSE NOW() END,
		       updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2`, workspaceID, staffID, lookup)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrPINTaken
	}
	if err != nil {
		return fmt.Errorf("set staff pin: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if lookup == nil {
		// Clearing a PIN signs the person out of every store device.
		if _, err := r.repos.DB.Exec(ctx, `DELETE FROM store_sessions WHERE staff_id = $1`, staffID); err != nil {
			return fmt.Errorf("end store sessions: %w", err)
		}
	}
	return nil
}

func (r *storeRepository) CheckPIN(ctx context.Context, workspaceID, staffID int, lookup []byte) (bool, error) {
	var ok bool
	err := r.repos.DB.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM staff WHERE workspace_id = $1 AND id = $2 AND pin_lookup = $3)`,
		workspaceID, staffID, lookup).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check staff pin: %w", err)
	}
	return ok, nil
}

func (r *storeRepository) CreateDevice(ctx context.Context, workspaceID, userID int, name string, tokenHash []byte) (int, error) {
	var id int
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO store_devices (workspace_id, created_by, name, token_hash)
		VALUES ($1, $2, $3, $4) RETURNING id`, workspaceID, nullIfZero(userID), name, tokenHash).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create store device: %w", err)
	}
	return id, nil
}

func (r *storeRepository) Devices(ctx context.Context, workspaceID int) ([]domain.StoreDevice, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, name, created_at, last_used_at, locked_until
		FROM store_devices WHERE workspace_id = $1 AND revoked_at IS NULL
		ORDER BY created_at, id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list store devices: %w", err)
	}
	defer rows.Close()
	var out []domain.StoreDevice
	for rows.Next() {
		var d domain.StoreDevice
		if err := rows.Scan(&d.ID, &d.WorkspaceID, &d.Name, &d.CreatedAt, &d.LastUsedAt, &d.LockedUntil); err != nil {
			return nil, fmt.Errorf("scan store device: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *storeRepository) RevokeDevice(ctx context.Context, workspaceID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE store_devices SET revoked_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND revoked_at IS NULL`, workspaceID, id)
	if err != nil {
		return fmt.Errorf("revoke store device: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := r.repos.DB.Exec(ctx, `DELETE FROM store_sessions WHERE device_id = $1`, id); err != nil {
		return fmt.Errorf("end device sessions: %w", err)
	}
	return nil
}

func (r *storeRepository) DeviceByToken(ctx context.Context, tokenHash []byte) (domain.StoreDevice, string, error) {
	var d domain.StoreDevice
	var business string
	err := r.repos.DB.QueryRow(ctx, `
		SELECT d.id, d.workspace_id, d.name, d.created_at, d.last_used_at, d.locked_until, w.name
		FROM store_devices d JOIN workspaces w ON w.id = d.workspace_id
		WHERE d.token_hash = $1 AND d.revoked_at IS NULL`, tokenHash).Scan(
		&d.ID, &d.WorkspaceID, &d.Name, &d.CreatedAt, &d.LastUsedAt, &d.LockedUntil, &business)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, "", ErrNotFound
	}
	if err != nil {
		return d, "", fmt.Errorf("store device: %w", err)
	}
	return d, business, nil
}

func (r *storeRepository) SignIn(ctx context.Context, deviceID int, lookup, sessionHash []byte, now time.Time, idle, maxLife time.Duration, maxFails int, lockFor time.Duration) (int, string, *time.Time, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, "", nil, fmt.Errorf("begin store sign-in: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var workspaceID int
	var locked *time.Time
	err = tx.QueryRow(ctx, `
		SELECT workspace_id, locked_until FROM store_devices
		WHERE id = $1 AND revoked_at IS NULL FOR UPDATE`, deviceID).Scan(&workspaceID, &locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil, ErrNotFound
	}
	if err != nil {
		return 0, "", nil, fmt.Errorf("lock store device: %w", err)
	}
	if locked != nil && locked.After(now) {
		return 0, "", locked, nil
	}

	var staffID int
	var first string
	err = tx.QueryRow(ctx, `
		SELECT id, first_name FROM staff
		WHERE workspace_id = $1 AND pin_lookup = $2 AND status = 'active'`, workspaceID, lookup).Scan(&staffID, &first)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			UPDATE store_devices
			SET failed_pins = CASE WHEN failed_pins + 1 >= $2 THEN 0 ELSE failed_pins + 1 END,
			    locked_until = CASE WHEN failed_pins + 1 >= $2 THEN $3::timestamptz ELSE NULL END
			WHERE id = $1 RETURNING locked_until`, deviceID, maxFails, now.Add(lockFor)).Scan(&locked)
		if err != nil {
			return 0, "", nil, fmt.Errorf("count wrong pin: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, "", nil, fmt.Errorf("commit wrong pin: %w", err)
		}
		return 0, "", locked, nil
	}
	if err != nil {
		return 0, "", nil, fmt.Errorf("find staff by pin: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE store_devices SET failed_pins = 0, locked_until = NULL, last_used_at = $2 WHERE id = $1`,
		deviceID, now); err != nil {
		return 0, "", nil, fmt.Errorf("reset device: %w", err)
	}
	// One person at a time per device: a new sign-in ends the last one.
	if _, err := tx.Exec(ctx, `DELETE FROM store_sessions WHERE device_id = $1`, deviceID); err != nil {
		return 0, "", nil, fmt.Errorf("end previous store session: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO store_sessions (device_id, staff_id, token_hash, expires_at, ends_at)
		VALUES ($1, $2, $3, $4, $5)`, deviceID, staffID, sessionHash, now.Add(idle), now.Add(maxLife)); err != nil {
		return 0, "", nil, fmt.Errorf("create store session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", nil, fmt.Errorf("commit store sign-in: %w", err)
	}
	return staffID, first, nil, nil
}

func (r *storeRepository) AccountBySession(ctx context.Context, sessionHash []byte, now time.Time, idle time.Duration) (domain.Account, error) {
	var (
		a                  domain.Account
		ws                 domain.Workspace
		wsBy               *int
		subStatus, subPlan *string
		subTrialEnds       *time.Time
		first, last, email string
	)
	err := r.repos.DB.QueryRow(ctx, `
		WITH live AS (
			UPDATE store_sessions ss SET expires_at = LEAST($2::timestamptz + $3::interval, ss.ends_at)
			FROM store_devices d, staff st
			WHERE ss.token_hash = $1 AND ss.expires_at > $2 AND ss.ends_at > $2
			  AND d.id = ss.device_id AND d.revoked_at IS NULL
			  AND st.id = ss.staff_id AND st.workspace_id = d.workspace_id
			  AND st.status = 'active' AND st.pin_lookup IS NOT NULL
			RETURNING ss.staff_id, d.workspace_id
		)
		SELECT st.id, st.first_name, COALESCE(st.last_name, ''), COALESCE(st.email, ''),
		       w.id, w.name, w.industry, w.team_size, w.state, w.time_zone, w.country, w.currency, w.tax_name, w.tax_number,
		       w.sales_tax_rate::float8, w.prices_include_tax, w.created_by, w.created_at,
		       `+effectiveStatus("sub", "$2")+`, sub.plan,
		       COALESCE(sub.trial_ends_at, w.created_at + $4::interval)
		FROM live
		JOIN staff st ON st.id = live.staff_id
		JOIN workspaces w ON w.id = live.workspace_id
		LEFT JOIN subscriptions sub ON sub.workspace_id = w.id
	`, sessionHash, now, idle, domain.TrialLength).Scan(
		&a.StoreStaffID, &first, &last, &email,
		&ws.ID, &ws.Name, &ws.Industry, &ws.TeamSize, &ws.State, &ws.TimeZone, &ws.Country, &ws.Currency, &ws.TaxName, &ws.TaxNumber, &ws.SaleTax.Rate, &ws.SaleTax.Inclusive, &wsBy, &ws.CreatedAt,
		&subStatus, &subPlan, &subTrialEnds,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Account{}, ErrNotFound
	}
	if err != nil {
		return domain.Account{}, fmt.Errorf("store account by session: %w", err)
	}
	if wsBy != nil {
		ws.CreatedBy = *wsBy
	}
	ws.Subscription = domain.Subscription{Status: domain.SubTrialing, Plan: "trial"}
	if subStatus != nil && subPlan != nil {
		ws.Subscription.Status, ws.Subscription.Plan = *subStatus, *subPlan
	}
	if subTrialEnds != nil {
		ws.Subscription.TrialEndsAt = *subTrialEnds
	}
	a.User = domain.User{Email: email, FullName: trimJoin(first, last)}
	a.Workspace = &ws
	a.Role = domain.RoleMember
	return a, nil
}

func (r *storeRepository) DeleteSession(ctx context.Context, sessionHash []byte) error {
	if _, err := r.repos.DB.Exec(ctx, `DELETE FROM store_sessions WHERE token_hash = $1`, sessionHash); err != nil {
		return fmt.Errorf("delete store session: %w", err)
	}
	return nil
}

func trimJoin(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " " + b
}
