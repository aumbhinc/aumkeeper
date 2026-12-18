package repository

import (
	"context"
	"errors"
	"strings"

	"aumkeeper/internal/customdomain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Shop owners' own domains (#1053, epic #1061). Every owner-facing method is
// scoped to a workspace; ActiveSlug is the only public lookup and answers
// only for active domains of enabled storefronts.

// StorefrontDomainDB is what StorefrontDomains needs; *pgxpool.Pool and
// pgx.Tx satisfy it.
type StorefrontDomainDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// StorefrontDomains implements customdomain.Store against Postgres.
type StorefrontDomains struct{ db StorefrontDomainDB }

// NewStorefrontDomains returns the Postgres-backed domain store.
func NewStorefrontDomains(db StorefrontDomainDB) *StorefrontDomains {
	return &StorefrontDomains{db: db}
}

var _ customdomain.Store = (*StorefrontDomains)(nil)

const maxDomainLastError = 2000

const storefrontDomainColumns = `id, workspace_id, hostname, status, verify_token, fly_cert_id,
	last_error, last_checked_at, activated_at, created_at, updated_at`

func scanStorefrontDomain(row pgx.Row) (customdomain.Domain, error) {
	var d customdomain.Domain
	var status string
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.Hostname, &status, &d.VerifyToken, &d.FlyCertID,
		&d.LastError, &d.LastCheckedAt, &d.ActivatedAt, &d.CreatedAt, &d.UpdatedAt)
	d.Status = customdomain.Status(status)
	return d, err
}

func collectStorefrontDomains(rows pgx.Rows, err error) ([]customdomain.Domain, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []customdomain.Domain
	for rows.Next() {
		d, err := scanStorefrontDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// Add saves hostname as pending for workspaceID. hostname must already be
// normalized with customdomain.Normalize.
//
// Several workspaces may be pending on one hostname: only proving ownership
// (verified or active) holds it, so a claim by someone who does not control
// the DNS never blocks the real owner (#1069). If another workspace has
// already proven it, the result is customdomain.ErrTaken. A workspace has at
// most one live domain, enforced by a unique index so concurrent adds cannot
// exceed it: adding a different hostname then returns customdomain.ErrLimit,
// and adding the same hostname again returns the existing row unchanged.
func (s *StorefrontDomains) Add(ctx context.Context, workspaceID int, hostname, verifyToken string) (customdomain.Domain, error) {
	if workspaceID <= 0 || hostname == "" || verifyToken == "" {
		return customdomain.Domain{}, customdomain.ErrInvalid
	}
	var holder int
	err := s.db.QueryRow(ctx, `
		SELECT workspace_id FROM storefront_domains
		WHERE hostname = $1 AND status IN ('verified', 'active')`, hostname).Scan(&holder)
	if err == nil && holder != workspaceID {
		return customdomain.Domain{}, customdomain.ErrTaken
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return customdomain.Domain{}, err
	}
	// Two tries: a concurrent Remove can free the workspace's slot between
	// the conflicting insert and the lookup of its live domain.
	for attempt := 0; attempt < 2; attempt++ {
		d, err := scanStorefrontDomain(s.db.QueryRow(ctx, `
			INSERT INTO storefront_domains (workspace_id, hostname, verify_token)
			VALUES ($1, $2, $3)
			ON CONFLICT (workspace_id) WHERE status IN ('pending', 'verified', 'active') DO NOTHING
			RETURNING `+storefrontDomainColumns, workspaceID, hostname, verifyToken))
		if err == nil {
			return d, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return customdomain.Domain{}, err
		}
		live, err := scanStorefrontDomain(s.db.QueryRow(ctx, `
			SELECT `+storefrontDomainColumns+` FROM storefront_domains
			WHERE workspace_id = $1 AND status IN ('pending', 'verified', 'active')`, workspaceID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return customdomain.Domain{}, err
		}
		if live.Hostname == hostname {
			return live, nil
		}
		return customdomain.Domain{}, customdomain.ErrLimit
	}
	return customdomain.Domain{}, customdomain.ErrLimit
}

// ListForWorkspace returns workspaceID's domains that are not removed,
// oldest first.
func (s *StorefrontDomains) ListForWorkspace(ctx context.Context, workspaceID int) ([]customdomain.Domain, error) {
	return collectStorefrontDomains(s.db.Query(ctx, `
		SELECT `+storefrontDomainColumns+` FROM storefront_domains
		WHERE workspace_id = $1 AND status <> 'removed'
		ORDER BY id`, workspaceID))
}

// Remove marks the domain removed, which frees the hostname for anyone.
// customdomain.ErrNotFound if id is not workspaceID's. Removing a domain
// that is already removed succeeds. The caller deletes the certificate.
func (s *StorefrontDomains) Remove(ctx context.Context, workspaceID int, id int64) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE storefront_domains
		SET status = 'removed',
		    updated_at = CASE WHEN status <> 'removed' THEN now() ELSE updated_at END
		WHERE id = $1 AND workspace_id = $2`, id, workspaceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return customdomain.ErrNotFound
	}
	return nil
}

// DueForCheck returns pending and verified domains not checked in the last
// minute, and active domains not checked in the last hour, never-checked and
// longest-waiting first. limit is clamped to 1..500.
func (s *StorefrontDomains) DueForCheck(ctx context.Context, limit int) ([]customdomain.Domain, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	return collectStorefrontDomains(s.db.Query(ctx, `
		SELECT `+storefrontDomainColumns+` FROM storefront_domains
		WHERE (status IN ('pending', 'verified')
		       AND (last_checked_at IS NULL OR last_checked_at < now() - interval '1 minute'))
		   OR (status = 'active'
		       AND (last_checked_at IS NULL OR last_checked_at < now() - interval '1 hour'))
		ORDER BY last_checked_at NULLS FIRST, id
		LIMIT $1`, limit))
}

// SetStatus records a check result and sets LastCheckedAt to now. An empty
// flyCertID keeps the stored one; lastError replaces the stored text (empty
// clears it). ActivatedAt is set the first time a domain becomes active. A
// removed domain stays removed: setting any other status on it returns
// customdomain.ErrNotFound, so a check racing the owner's Remove cannot
// bring the domain back.
func (s *StorefrontDomains) SetStatus(ctx context.Context, id int64, st customdomain.Status, flyCertID, lastError string) error {
	switch st {
	case customdomain.StatusPending, customdomain.StatusVerified, customdomain.StatusActive,
		customdomain.StatusFailed, customdomain.StatusRemoved:
	default:
		return customdomain.ErrInvalid
	}
	if len(lastError) > maxDomainLastError {
		lastError = strings.ToValidUTF8(lastError[:maxDomainLastError], "")
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE storefront_domains
		SET status = $2,
		    fly_cert_id = CASE WHEN $3 <> '' THEN $3 ELSE fly_cert_id END,
		    last_error = $4,
		    last_checked_at = now(),
		    activated_at = CASE WHEN $2 = 'active' THEN COALESCE(activated_at, now()) ELSE activated_at END,
		    updated_at = now()
		WHERE id = $1 AND (status <> 'removed' OR $2 = 'removed')`,
		id, string(st), flyCertID, lastError)
	if isUniqueViolation(err) {
		return customdomain.ErrTaken
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return customdomain.ErrNotFound
	}
	return nil
}

// ActiveSlug returns the slug of the enabled storefront served at hostname.
// ok is false for unknown hosts, domains that are not active, and disabled
// or missing storefronts. It does not check the plan; serving goes through
// ActiveHost and a plan check (#1069).
func (s *StorefrontDomains) ActiveSlug(ctx context.Context, hostname string) (string, bool, error) {
	slug, _, ok, err := s.ActiveHost(ctx, hostname)
	return slug, ok, err
}

// ActiveHost is ActiveSlug plus the workspace that owns the domain, so the
// caller can check that its plan still includes a custom domain.
func (s *StorefrontDomains) ActiveHost(ctx context.Context, hostname string) (slug string, workspaceID int, ok bool, err error) {
	hostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostname)), ".")
	if hostname == "" {
		return "", 0, false, nil
	}
	err = s.db.QueryRow(ctx, `
		SELECT s.slug, d.workspace_id FROM storefront_domains d
		JOIN storefronts s ON s.workspace_id = d.workspace_id
		WHERE d.hostname = $1 AND d.status = 'active' AND s.enabled`, hostname).Scan(&slug, &workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return slug, workspaceID, true, nil
}

// CountActiveOrPending counts workspaceID's domains that hold their
// hostname and are in progress or serving (pending, verified or active),
// for plan limits: the Intelligent plan allows one per storefront.
func (s *StorefrontDomains) CountActiveOrPending(ctx context.Context, workspaceID int) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `
		SELECT count(*) FROM storefront_domains
		WHERE workspace_id = $1 AND status IN ('pending', 'verified', 'active')`, workspaceID).Scan(&n)
	return n, err
}
