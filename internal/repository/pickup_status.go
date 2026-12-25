package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// PickupStatusLinkTTL is how long a private order status link works.
// Collected and cancelled orders stay viewable until the link expires.
const PickupStatusLinkTTL = 60 * 24 * time.Hour

// ErrStatusLink is returned for any link that does not open an order:
// unknown, malformed, expired, revoked or for another store. Callers must
// not tell these apart for the visitor.
var ErrStatusLink = errors.New("pickup status link not valid")

// PickupStatus is what a guest may see about their own order. It holds no
// contact details: anyone holding the link can read it.
type PickupStatus struct {
	OrderID    int
	Number     int
	Stage      string // new, accepted, preparing, ready, collected or cancelled
	PlacedAt   time.Time
	UpdatedAt  time.Time
	DueCents   int64
	TotalCents int64
	// TaxIncludedCents is the tax inside the total, called TaxName; 0 when
	// the prices did not include it.
	TaxIncludedCents int64
	TaxName          string
	Lines            []PickupStatusLine
	Times            PickupTimes // of an open order
	// EstimateAt is when the store said an accepted order is ready.
	EstimateAt *time.Time
	// DeclineReason is why the store declined, if it did.
	DeclineReason string
	// Uncollected is true when a ready order was released because nobody
	// came for it (#1556).
	Uncollected bool
	Deadlines   PickupDeadlines
}

type PickupStatusLine struct {
	Name       string
	Quantity   int
	TotalCents int64
}

// Terminal reports whether the order can no longer change.
func (s PickupStatus) Terminal() bool { return s.Stage == "collected" || s.Stage == "cancelled" }

type pickupStatusDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func statusLinkDigest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// validStatusToken rejects anything that is not the shape IssuePickupStatusLink
// makes, before it reaches the database.
func validStatusToken(token string) bool {
	if len(token) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil
}

// IssuePickupStatusLink creates the order's private status link, replacing
// any earlier one (which stops working). It returns the secret, which is
// never stored. The order must be an online pickup order of workspaceID.
func IssuePickupStatusLink(ctx context.Context, db StorefrontQueryer, workspaceID, orderID int, now time.Time) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	var issued int
	err := db.QueryRow(ctx, `
		INSERT INTO pickup_status_links (order_id, workspace_id, token_digest, issued_at, expires_at)
		SELECT o.id, o.workspace_id, $3, $4, $5 FROM orders o
		WHERE o.id = $1 AND o.workspace_id = $2 AND o.channel = $6
		ON CONFLICT (order_id) DO UPDATE
		SET token_digest = EXCLUDED.token_digest, issued_at = EXCLUDED.issued_at,
		    expires_at = EXCLUDED.expires_at, revoked_at = NULL
		RETURNING order_id
	`, orderID, workspaceID, statusLinkDigest(token), now.UTC(), now.UTC().Add(PickupStatusLinkTTL), domain.OrderChannelOnlinePickup).Scan(&issued)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("issue pickup status link: %w", err)
	}
	return token, nil
}

// RevokePickupStatusLink stops the order's current link from working.
func RevokePickupStatusLink(ctx context.Context, db CommerceDB, workspaceID, orderID int, now time.Time) error {
	_, err := db.Exec(ctx, `
		UPDATE pickup_status_links SET revoked_at = $3
		WHERE order_id = $1 AND workspace_id = $2 AND revoked_at IS NULL
	`, orderID, workspaceID, now.UTC())
	return err
}

// PickupStatusByToken opens the order behind a status link, only within the
// store the link was opened from. Opening the link changes nothing.
func PickupStatusByToken(ctx context.Context, db pickupStatusDB, workspaceID int, token string, now time.Time) (PickupStatus, error) {
	var s PickupStatus
	if workspaceID <= 0 || !validStatusToken(token) {
		return s, ErrStatusLink
	}
	err := db.QueryRow(ctx, `
		SELECT o.id, o.number,
		       CASE o.status
		         WHEN 'cancelled' THEN 'cancelled'
		         WHEN 'fulfilled' THEN 'collected'
		         ELSE COALESCE(p.stage, 'new')
		       END,
		       o.created_at,
		       GREATEST(o.created_at, o.updated_at, p.accepted_at, p.preparing_at, p.ready_at, p.collected_at),
		       ROUND(GREATEST(0, COALESCE(i.amount, o.total) - COALESCE(i.amount_paid, 0)) * 100)::bigint,
		       ROUND(o.total * 100)::bigint,
		       CASE WHEN o.tax_inclusive THEN ROUND(o.tax * 100)::bigint ELSE 0 END, COALESCE(o.tax_name, ''),
		       p.estimate_at, COALESCE(p.decline_reason, ''), COALESCE(p.expired_by_system_at IS NOT NULL AND p.ready_at IS NOT NULL, false)
		FROM pickup_status_links l
		JOIN orders o ON o.id = l.order_id AND o.workspace_id = l.workspace_id
		LEFT JOIN pickup_workflows p ON p.order_id = o.id
		LEFT JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id AND i.status <> 'void'
		WHERE l.token_digest = $1 AND l.workspace_id = $2 AND o.channel = $3
		  AND l.revoked_at IS NULL AND l.expires_at > $4
	`, statusLinkDigest(token), workspaceID, domain.OrderChannelOnlinePickup, now.UTC()).Scan(
		&s.OrderID, &s.Number, &s.Stage, &s.PlacedAt, &s.UpdatedAt, &s.DueCents, &s.TotalCents, &s.TaxIncludedCents, &s.TaxName,
		&s.EstimateAt, &s.DeclineReason, &s.Uncollected)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrStatusLink
	}
	if err != nil {
		return s, fmt.Errorf("read pickup status: %w", err)
	}
	if s.Deadlines, err = PickupDeadlinesFor(ctx, db, workspaceID, s.OrderID); err != nil {
		return s, err
	}
	rows, err := db.Query(ctx, `
		SELECT name, quantity, ROUND(line_total * 100)::bigint
		FROM order_items WHERE order_id = $1 ORDER BY id
	`, s.OrderID)
	if err != nil {
		return s, fmt.Errorf("read pickup status lines: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var line PickupStatusLine
		if err := rows.Scan(&line.Name, &line.Quantity, &line.TotalCents); err != nil {
			return s, err
		}
		s.Lines = append(s.Lines, line)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	times, err := PickupTimesFor(ctx, db, workspaceID, []int{s.OrderID})
	s.Times = times[s.OrderID]
	return s, err
}

// FindPickupForRecovery matches an order number and the email typed at
// checkout, within one store. It returns ErrNotFound for any mismatch so
// the caller can answer every request the same way.
func FindPickupForRecovery(ctx context.Context, db StorefrontQueryer, workspaceID int, code, email string) (orderID int, to string, err error) {
	number, ok := parseOrderCode(code)
	email = strings.TrimSpace(email)
	if workspaceID <= 0 || !ok || email == "" || len(email) > 254 {
		return 0, "", ErrNotFound
	}
	err = db.QueryRow(ctx, `
		SELECT o.id, p.checkout_email FROM orders o
		JOIN pickup_workflows p ON p.order_id = o.id
		WHERE o.workspace_id = $1 AND o.number = $2 AND o.channel = $3
		  AND p.checkout_email <> '' AND lower(p.checkout_email) = lower($4)
	`, workspaceID, number, domain.OrderChannelOnlinePickup, email).Scan(&orderID, &to)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	return orderID, to, err
}

// parseOrderCode accepts ORD-0042, ord-42 or 42.
func parseOrderCode(code string) (int, bool) {
	code = strings.TrimSpace(strings.ToUpper(code))
	code = strings.TrimPrefix(code, "ORD-")
	code = strings.TrimPrefix(code, "#")
	if code == "" || len(code) > 9 {
		return 0, false
	}
	n := 0
	for _, r := range code {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, n > 0
}

// RevokeStatusLink lets staff stop an online pickup order's current status
// link, for example when it was sent to the wrong address. The order must be
// an online pickup order of workspaceID, else ErrNotFound (the same answer
// for another business's order). It reports whether a working link was
// stopped; revoking twice, or an order that never had a link, is not an
// error. The guest can get a new link from the store's order page with
// their order number and email.
func (r *PickupWorkflowRepository) RevokeStatusLink(ctx context.Context, workspaceID, orderID int, now time.Time) (bool, error) {
	var exists bool
	if err := r.repos.DB.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM orders WHERE id = $1 AND workspace_id = $2 AND channel = $3)
	`, orderID, workspaceID, domain.OrderChannelOnlinePickup).Scan(&exists); err != nil {
		return false, fmt.Errorf("find pickup order: %w", err)
	}
	if !exists {
		return false, ErrNotFound
	}
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE pickup_status_links SET revoked_at = $3
		WHERE order_id = $1 AND workspace_id = $2 AND revoked_at IS NULL AND expires_at > $3
	`, orderID, workspaceID, now.UTC())
	if err != nil {
		return false, fmt.Errorf("revoke pickup status link: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
