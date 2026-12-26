package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Aum Influencer registration (#1209). Every person-facing function takes
// the signed-in user's ID and touches only that person's rows; only the
// admin functions read or verify across people.

// ErrTooManyCredentials is returned when a person already has the most
// live credentials allowed.
var ErrTooManyCredentials = errors.New("too many credentials")

var (
	// ErrAlreadyRegistered: a registration form was sent for a person who
	// is already registered and active (a repeated or old form).
	ErrAlreadyRegistered = errors.New("already registered")
	// ErrStaleSave: the details changed, or the registration was
	// withdrawn, after the edit form was opened. Nothing was saved.
	ErrStaleSave = errors.New("registration changed since the form was opened")
	// ErrRegistrationWithdrawn: a credential can't be marked verified while
	// its owner's registration is withdrawn. Revocation is still allowed.
	ErrRegistrationWithdrawn = errors.New("registration withdrawn")
)

// RegisterInfluencer registers userID as an Aum Influencer, or registers
// them again after they withdrew: a deliberate step, never a side effect of
// an edit. ErrAlreadyRegistered when they are already registered.
func RegisterInfluencer(ctx context.Context, pool *pgxpool.Pool, userID int, in domain.InfluencerInput) error {
	in, err := in.Normalize()
	if err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `
		INSERT INTO influencers (user_id, display_name, classification, summary)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id) DO UPDATE
		SET display_name = EXCLUDED.display_name, classification = EXCLUDED.classification,
		    summary = EXCLUDED.summary, updated_at = NOW(), withdrawn_at = NULL
		WHERE influencers.withdrawn_at IS NOT NULL`,
		userID, in.DisplayName, string(in.Classification), in.Summary)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyRegistered
	}
	return nil
}

// UpdateInfluencer changes an active registration's details. seen is the
// UpdatedAt the edit form was opened at; if the details changed or the
// registration was withdrawn since, nothing is saved and ErrStaleSave says
// so. It never reactivates a withdrawn registration.
func UpdateInfluencer(ctx context.Context, pool *pgxpool.Pool, userID int, in domain.InfluencerInput, seen time.Time) error {
	in, err := in.Normalize()
	if err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `
		UPDATE influencers SET display_name = $2, classification = $3, summary = $4, updated_at = NOW()
		WHERE user_id = $1 AND withdrawn_at IS NULL AND updated_at = $5`,
		userID, in.DisplayName, string(in.Classification), in.Summary, seen)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStaleSave
	}
	return nil
}

// WithdrawInfluencer withdraws userID's registration. Credentials and the
// verification record are kept. end runs in the same transaction, holding
// the registration's lock, and ends the person's open assignments (#1212):
// either both happen or neither does.
func WithdrawInfluencer(ctx context.Context, pool *pgxpool.Pool, userID int, end func(context.Context, pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE influencers SET withdrawn_at = NOW(), updated_at = NOW()
		WHERE user_id = $1 AND withdrawn_at IS NULL`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := end(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AddCredential declares a credential for userID, who must be registered
// and not withdrawn. It starts unverified.
func AddCredential(ctx context.Context, pool *pgxpool.Pool, userID int, in domain.CredentialInput) (int64, error) {
	in, err := in.Normalize()
	if err != nil {
		return 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// Lock the registration so two adds cannot both pass the limit.
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM influencers WHERE user_id = $1 AND withdrawn_at IS NULL FOR UPDATE`, userID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM influencer_credentials WHERE user_id = $1 AND removed_at IS NULL`, userID).Scan(&live); err != nil {
		return 0, err
	}
	if live >= domain.MaxCredentials {
		return 0, ErrTooManyCredentials
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO influencer_credentials (user_id, kind, title, issuer, region, expires_on)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		userID, string(in.Kind), in.Title, in.Issuer, in.Region, in.ExpiresOn).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// RemoveCredential removes one of userID's own credentials. Another
// person's credential is ErrNotFound. The verification record is kept.
func RemoveCredential(ctx context.Context, pool *pgxpool.Pool, userID int, credentialID int64) error {
	tag, err := pool.Exec(ctx, `UPDATE influencer_credentials SET removed_at = NOW()
		WHERE id = $1 AND user_id = $2 AND removed_at IS NULL`, credentialID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetInfluencer returns userID's registration with their live credentials,
// or ErrNotFound.
func GetInfluencer(ctx context.Context, pool *pgxpool.Pool, userID int) (domain.Influencer, error) {
	list, err := listInfluencers(ctx, pool, `WHERE i.user_id = $1`, userID)
	if err != nil {
		return domain.Influencer{}, err
	}
	if len(list) == 0 {
		return domain.Influencer{}, ErrNotFound
	}
	return list[0], nil
}

// ListInfluencersForAdmin returns every registration, newest first, for
// AumKeeper staff (ADMIN_EMAILS) who verify credentials.
func ListInfluencersForAdmin(ctx context.Context, pool *pgxpool.Pool) ([]domain.Influencer, error) {
	return listInfluencers(ctx, pool, ``)
}

// RecordVerification adds a verification outcome for a live credential.
// admin is the platform admin's email; method says how it was checked. It
// takes the registration's lock, so it is ordered with a withdrawal: a
// credential is never marked verified while its owner's registration is
// withdrawn (ErrRegistrationWithdrawn). Rejecting or revoking is allowed.
func RecordVerification(ctx context.Context, pool *pgxpool.Pool, admin string, credentialID int64, outcome, method string) error {
	method = strings.TrimSpace(method)
	admin = strings.TrimSpace(admin)
	switch outcome {
	case domain.VerificationVerified, domain.VerificationRejected, domain.VerificationRevoked:
	default:
		return domain.ErrInvalidInfluencer
	}
	if method == "" || len([]rune(method)) > 500 || admin == "" {
		return domain.ErrInvalidInfluencer
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var withdrawn bool
	if err := tx.QueryRow(ctx, `
		SELECT i.withdrawn_at IS NOT NULL FROM influencer_credentials c
		JOIN influencers i ON i.user_id = c.user_id
		WHERE c.id = $1 AND c.removed_at IS NULL
		FOR UPDATE OF i`, credentialID).Scan(&withdrawn); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if withdrawn && outcome == domain.VerificationVerified {
		return ErrRegistrationWithdrawn
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO influencer_verifications (credential_id, outcome, method, recorded_by)
		VALUES ($1, $2, $3, $4)`, credentialID, outcome, method, admin); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func listInfluencers(ctx context.Context, pool *pgxpool.Pool, where string, args ...any) ([]domain.Influencer, error) {
	rows, err := pool.Query(ctx, `
		SELECT i.user_id, u.email, i.display_name, i.classification, i.summary, i.created_at, i.updated_at, i.withdrawn_at
		FROM influencers i JOIN users u ON u.id = i.user_id `+where+`
		ORDER BY i.created_at DESC, i.user_id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("influencers: %w", err)
	}
	var out []domain.Influencer
	index := map[int]int{}
	for rows.Next() {
		var i domain.Influencer
		var class string
		if err := rows.Scan(&i.UserID, &i.Email, &i.DisplayName, &class, &i.Summary, &i.CreatedAt, &i.UpdatedAt, &i.WithdrawnAt); err != nil {
			rows.Close()
			return nil, err
		}
		i.Classification = domain.Classification(class)
		index[i.UserID] = len(out)
		out = append(out, i)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	ids := make([]int, 0, len(out))
	for _, i := range out {
		ids = append(ids, i.UserID)
	}
	crows, err := pool.Query(ctx, `
		SELECT c.user_id, c.id, c.kind, c.title, c.issuer, c.region, c.expires_on, c.declared_at,
		       COALESCE(v.outcome, ''), COALESCE(v.method, ''), COALESCE(v.recorded_by, ''), v.recorded_at
		FROM influencer_credentials c
		LEFT JOIN LATERAL (
			SELECT outcome, method, recorded_by, recorded_at FROM influencer_verifications
			WHERE credential_id = c.id ORDER BY recorded_at DESC, id DESC LIMIT 1
		) v ON true
		WHERE c.user_id = ANY($1) AND c.removed_at IS NULL
		ORDER BY c.declared_at, c.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("influencer credentials: %w", err)
	}
	defer crows.Close()
	for crows.Next() {
		var uid int
		var c domain.Credential
		var kind string
		if err := crows.Scan(&uid, &c.ID, &kind, &c.Title, &c.Issuer, &c.Region, &c.ExpiresOn, &c.DeclaredAt,
			&c.LastOutcome, &c.LastMethod, &c.LastBy, &c.LastAt); err != nil {
			return nil, err
		}
		c.Kind = domain.CredentialKind(kind)
		if k, ok := index[uid]; ok {
			out[k].Credentials = append(out[k].Credentials, c)
		}
	}
	return out, crows.Err()
}
