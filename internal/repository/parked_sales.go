package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ParkedSale is a counter sale put aside to serve someone else (#443).
// Payload is the cart as JSON; its shape belongs to the service.
type ParkedSale struct {
	ID           int
	WorkspaceID  int
	ParkedBy     int
	ParkedByName string
	Label        string
	Items        int
	Payload      json.RawMessage
	Status       string
	ClosedBy     int
	ClosedByName string
	ClosedAt     *time.Time
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

// Parked sale statuses.
const (
	ParkedOpen      = "parked"
	ParkedResumed   = "resumed"
	ParkedDiscarded = "discarded"
)

// ErrParkedClosed is returned when a parked sale was already resumed or
// discarded, or has expired. Get tells which.
var ErrParkedClosed = errors.New("parked sale closed")

// ParkedSales stores parked sales. Every call is scoped to one workspace.
type ParkedSales struct{ repos *Repositories }

// NewParkedSales returns the parked sale store.
func NewParkedSales(r *Repositories) *ParkedSales { return &ParkedSales{repos: r} }

const parkedColumns = `s.id, s.workspace_id, COALESCE(s.parked_by, 0), COALESCE(NULLIF(pu.full_name, ''), pu.email, ''),
	s.label, s.items, s.payload, s.status, COALESCE(s.closed_by, 0), COALESCE(NULLIF(cu.full_name, ''), cu.email, ''),
	s.closed_at, s.created_at, s.expires_at`

const parkedFrom = ` FROM parked_sales s
	LEFT JOIN users pu ON pu.id = s.parked_by
	LEFT JOIN users cu ON cu.id = s.closed_by`

func scanParked(row pgx.Row) (ParkedSale, error) {
	var p ParkedSale
	err := row.Scan(&p.ID, &p.WorkspaceID, &p.ParkedBy, &p.ParkedByName, &p.Label, &p.Items, &p.Payload, &p.Status,
		&p.ClosedBy, &p.ClosedByName, &p.ClosedAt, &p.CreatedAt, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ParkedSale{}, ErrNotFound
	}
	return p, err
}

// Create parks a cart until expires. key is the order form's one-time key
// ("" for none), which payload holds as "token". A key is used up once, by
// an order or by a parked sale: a second Create returns the first parked
// sale, and one for an order already placed is *ErrAlreadyPlaced.
func (s *ParkedSales) Create(ctx context.Context, ws, by int, key, label string, items int, payload json.RawMessage, expires time.Time) (ParkedSale, error) {
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return ParkedSale{}, err
	}
	defer tx.Rollback(ctx)
	orderID, id, err := lockSaleKey(ctx, tx, ws, key)
	if err != nil {
		return ParkedSale{}, err
	}
	if orderID != 0 {
		return ParkedSale{}, &ErrAlreadyPlaced{ID: orderID}
	}
	if id == 0 {
		if err := tx.QueryRow(ctx, `
			INSERT INTO parked_sales (workspace_id, parked_by, label, items, payload, expires_at)
			VALUES ($1, NULLIF($2, 0), $3, $4, $5, $6) RETURNING id`, ws, by, label, items, payload, expires).Scan(&id); err != nil {
			return ParkedSale{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return ParkedSale{}, err
	}
	return s.Get(ctx, ws, id)
}

// ByKey returns the parked sale that used up an order form's one-time key,
// in any status, or ErrNotFound.
func (s *ParkedSales) ByKey(ctx context.Context, ws int, key string) (ParkedSale, error) {
	id, err := parkedWithKey(ctx, s.repos.DB, ws, key)
	if err != nil {
		return ParkedSale{}, err
	}
	return s.Get(ctx, ws, id)
}

// parkedWithKey is the id of the parked sale that used up key, or 0. A key
// is only ever sent again within hours, so older sales need not be read:
// naming every status lets idx_parked_sales_workspace skip them. At most one
// has the key; an ORDER BY or LIMIT here would read the whole table instead.
func parkedWithKey(ctx context.Context, q db, ws int, key string) (int, error) {
	if key == "" {
		return 0, nil
	}
	var id int
	err := q.QueryRow(ctx, `SELECT id FROM parked_sales
		WHERE workspace_id = $1 AND status IN ('parked', 'resumed', 'discarded') AND created_at > NOW() - INTERVAL '7 days'
		  AND payload->>'token' = $2`, ws, key).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("parked sale by key: %w", err)
	}
	return id, nil
}

// lockSaleKey says what used up an order form's one-time key: an order, a
// parked sale, or neither. It locks the workspace row, as placing an order
// does, so the answer holds until tx ends.
func lockSaleKey(ctx context.Context, tx pgx.Tx, ws int, key string) (orderID, parkedID int, err error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, ws); err != nil {
		return 0, 0, fmt.Errorf("lock workspace: %w", err)
	}
	if key == "" {
		return 0, 0, nil
	}
	err = tx.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, ws, key).Scan(&orderID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, fmt.Errorf("order by key: %w", err)
	}
	parkedID, err = parkedWithKey(ctx, tx, ws, key)
	return orderID, parkedID, err
}

// Get returns one of the workspace's parked sales, in any status, or
// ErrNotFound.
func (s *ParkedSales) Get(ctx context.Context, ws, id int) (ParkedSale, error) {
	return scanParked(s.repos.DB.QueryRow(ctx, `SELECT `+parkedColumns+parkedFrom+` WHERE s.workspace_id = $1 AND s.id = $2`, ws, id))
}

// ListOpen returns the workspace's parked sales that can still be resumed,
// oldest first.
func (s *ParkedSales) ListOpen(ctx context.Context, ws int) ([]ParkedSale, error) {
	rows, err := s.repos.DB.Query(ctx, `SELECT `+parkedColumns+parkedFrom+`
		WHERE s.workspace_id = $1 AND s.status = 'parked' AND s.expires_at > NOW()
		ORDER BY s.created_at, s.id`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ParkedSale
	for rows.Next() {
		p, err := scanParked(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CountOpen counts the workspace's parked sales that can still be resumed.
func (s *ParkedSales) CountOpen(ctx context.Context, ws int) (int, error) {
	var n int
	err := s.repos.DB.QueryRow(ctx, `SELECT COUNT(*) FROM parked_sales
		WHERE workspace_id = $1 AND status = 'parked' AND expires_at > NOW()`, ws).Scan(&n)
	return n, err
}

// Close resumes or discards an open parked sale, once. A sale that is not
// open any more (resumed, discarded or expired) is ErrParkedClosed; one
// that does not exist in the workspace is ErrNotFound. key names the till's
// request ("" for none): the same person repeating it, because the answer
// was lost, gets the same sale again.
func (s *ParkedSales) Close(ctx context.Context, ws, id, by int, status, key string) (ParkedSale, error) {
	if status != ParkedResumed && status != ParkedDiscarded {
		return ParkedSale{}, errors.New("parked sale: bad status " + status)
	}
	var got int
	err := s.repos.DB.QueryRow(ctx, `
		UPDATE parked_sales SET status = $4, closed_by = NULLIF($3, 0), closed_at = NOW(),
			payload = CASE WHEN $5 = '' THEN payload ELSE payload || jsonb_build_object('closed_key', $5::text) END
		WHERE workspace_id = $1 AND id = $2 AND status = 'parked' AND expires_at > NOW()
		RETURNING id`, ws, id, by, status, key).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		p, gerr := s.Get(ctx, ws, id)
		if gerr != nil {
			return ParkedSale{}, gerr
		}
		var closed struct {
			Key string `json:"closed_key"`
		}
		_ = json.Unmarshal(p.Payload, &closed)
		if key != "" && closed.Key == key && p.Status == status && p.ClosedBy == by {
			return p, nil
		}
		return ParkedSale{}, ErrParkedClosed
	}
	if err != nil {
		return ParkedSale{}, err
	}
	return s.Get(ctx, ws, id)
}
