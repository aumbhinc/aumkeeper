package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrTwoFactorOn is returned when setup is started for someone who
// already has two-factor sign-in on.
var ErrTwoFactorOn = errors.New("two-factor sign-in is already on")

// TwoFactorState is one person's two-factor record.
type TwoFactorState struct {
	Secret   []byte
	Enabled  bool
	LastStep int64
	// CodesLeft is how many unused recovery codes they have.
	CodesLeft int
}

// TwoFactorRepository stores two-factor sign-in (#468).
type TwoFactorRepository interface {
	// State returns the person's record, or ErrNotFound if they have none.
	State(ctx context.Context, userID int) (TwoFactorState, error)
	// BeginSetup saves a new secret waiting for its first code, replacing
	// an unfinished setup. ErrTwoFactorOn if it is already on.
	BeginSetup(ctx context.Context, userID int, secret []byte) error
	// UseStep accepts an authenticator code's step if it is newer than any
	// accepted before. With enable, it also turns two-factor on (for a
	// setup waiting for its first code), stores the recovery codes and
	// ends the person's other sessions. It reports whether it accepted.
	UseStep(ctx context.Context, userID int, step int64, enable bool, recoveryHashes [][]byte, keepSession []byte) (bool, error)
	// UseRecoveryCode marks an unused recovery code used, for someone with
	// two-factor on. It reports whether it did.
	UseRecoveryCode(ctx context.Context, userID int, codeHash []byte) (bool, error)
	// ReplaceRecoveryCodes drops every recovery code and stores these.
	ReplaceRecoveryCodes(ctx context.Context, userID int, hashes [][]byte) error
	// Disable removes the authenticator and recovery codes.
	Disable(ctx context.Context, userID int) error

	// PendingSession returns the user of an unexpired session that waits
	// for a second factor, and its wrong-code count. ErrNotFound otherwise.
	PendingSession(ctx context.Context, sessionHash []byte, now time.Time) (domain.User, int, error)
	// RecordFailure counts a wrong code on the session and returns the
	// new count.
	RecordFailure(ctx context.Context, sessionHash []byte) (int, error)
	// CompleteSession clears the session's pending state.
	CompleteSession(ctx context.Context, sessionHash []byte) error

	// SetRequired turns the business's two-factor requirement on or off.
	SetRequired(ctx context.Context, workspaceID int, on bool) error
}

type twoFactorRepository struct{ repos *Repositories }

func NewTwoFactorRepository(r *Repositories) TwoFactorRepository {
	return &twoFactorRepository{repos: r}
}

func (r *twoFactorRepository) State(ctx context.Context, userID int) (TwoFactorState, error) {
	var st TwoFactorState
	var enabledAt *time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT tf.secret, tf.enabled_at, tf.last_step,
		       (SELECT count(*) FROM user_recovery_codes c WHERE c.user_id = tf.user_id AND c.used_at IS NULL)
		FROM user_two_factor tf WHERE tf.user_id = $1`, userID).
		Scan(&st.Secret, &enabledAt, &st.LastStep, &st.CodesLeft)
	if errors.Is(err, pgx.ErrNoRows) {
		return TwoFactorState{}, ErrNotFound
	}
	if err != nil {
		return TwoFactorState{}, fmt.Errorf("two-factor state: %w", err)
	}
	st.Enabled = enabledAt != nil
	return st, nil
}

func (r *twoFactorRepository) BeginSetup(ctx context.Context, userID int, secret []byte) error {
	tag, err := r.repos.DB.Exec(ctx, `
		INSERT INTO user_two_factor (user_id, secret) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET secret = EXCLUDED.secret, last_step = 0, created_at = NOW()
		WHERE user_two_factor.enabled_at IS NULL`, userID, secret)
	if err != nil {
		return fmt.Errorf("begin two-factor setup: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTwoFactorOn
	}
	return nil
}

func (r *twoFactorRepository) UseStep(ctx context.Context, userID int, step int64, enable bool, recoveryHashes [][]byte, keepSession []byte) (bool, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("use step: %w", err)
	}
	defer tx.Rollback(ctx)
	// enable is only for a setup waiting for its first code; otherwise the
	// code must belong to an authenticator that is on.
	tag, err := tx.Exec(ctx, `
		UPDATE user_two_factor
		SET last_step = $2, enabled_at = CASE WHEN $3 THEN NOW() ELSE enabled_at END
		WHERE user_id = $1 AND last_step < $2 AND (enabled_at IS NULL) = $3`, userID, step, enable)
	if err != nil {
		return false, fmt.Errorf("use step: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if enable {
		if err := replaceRecoveryCodes(ctx, tx, userID, recoveryHashes); err != nil {
			return false, err
		}
		// Turning it on signs the person out everywhere else, so a session
		// opened before (perhaps by someone else) doesn't skip the code.
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, userID, keepSession); err != nil {
			return false, fmt.Errorf("end other sessions: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("use step: %w", err)
	}
	return true, nil
}

func replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, userID int, hashes [][]byte) error {
	if _, err := tx.Exec(ctx, `DELETE FROM user_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("drop recovery codes: %w", err)
	}
	for _, h := range hashes {
		if _, err := tx.Exec(ctx, `INSERT INTO user_recovery_codes (user_id, code_hash) VALUES ($1, $2)`, userID, h); err != nil {
			return fmt.Errorf("store recovery code: %w", err)
		}
	}
	return nil
}

func (r *twoFactorRepository) UseRecoveryCode(ctx context.Context, userID int, codeHash []byte) (bool, error) {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE user_recovery_codes c SET used_at = NOW()
		WHERE c.user_id = $1 AND c.code_hash = $2 AND c.used_at IS NULL
		  AND EXISTS (SELECT 1 FROM user_two_factor tf WHERE tf.user_id = $1 AND tf.enabled_at IS NOT NULL)`, userID, codeHash)
	if err != nil {
		return false, fmt.Errorf("use recovery code: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (r *twoFactorRepository) ReplaceRecoveryCodes(ctx context.Context, userID int, hashes [][]byte) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("replace recovery codes: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := replaceRecoveryCodes(ctx, tx, userID, hashes); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *twoFactorRepository) Disable(ctx context.Context, userID int) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("disable two-factor: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM user_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("disable two-factor: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_two_factor WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("disable two-factor: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *twoFactorRepository) PendingSession(ctx context.Context, sessionHash []byte, now time.Time) (domain.User, int, error) {
	var u domain.User
	var failures int
	err := r.repos.DB.QueryRow(ctx, `
		SELECT u.id, u.email, u.full_name, u.email_verified_at, u.created_at, s.second_factor_failures
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > $2 AND s.second_factor_pending`, sessionHash, now).
		Scan(&u.ID, &u.Email, &u.FullName, &u.EmailVerifiedAt, &u.CreatedAt, &failures)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, 0, ErrNotFound
	}
	if err != nil {
		return domain.User{}, 0, fmt.Errorf("pending session: %w", err)
	}
	return u, failures, nil
}

func (r *twoFactorRepository) RecordFailure(ctx context.Context, sessionHash []byte) (int, error) {
	var n int
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE sessions SET second_factor_failures = second_factor_failures + 1
		WHERE token_hash = $1 RETURNING second_factor_failures`, sessionHash).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("record wrong code: %w", err)
	}
	return n, nil
}

func (r *twoFactorRepository) CompleteSession(ctx context.Context, sessionHash []byte) error {
	if _, err := r.repos.DB.Exec(ctx, `
		UPDATE sessions SET second_factor_pending = FALSE, second_factor_failures = 0
		WHERE token_hash = $1`, sessionHash); err != nil {
		return fmt.Errorf("complete second factor: %w", err)
	}
	return nil
}

func (r *twoFactorRepository) SetRequired(ctx context.Context, workspaceID int, on bool) error {
	if _, err := r.repos.DB.Exec(ctx, `UPDATE workspaces SET require_two_factor = $2, updated_at = NOW() WHERE id = $1`, workspaceID, on); err != nil {
		return fmt.Errorf("set two-factor requirement: %w", err)
	}
	return nil
}
