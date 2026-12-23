package repository

import (
	"context"
	"encoding/json"
	"errors"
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

// Create parks a cart until expires.
func (s *ParkedSales) Create(ctx context.Context, ws, by int, label string, items int, payload json.RawMessage, expires time.Time) (ParkedSale, error) {
	var id int
	err := s.repos.DB.QueryRow(ctx, `
		INSERT INTO parked_sales (workspace_id, parked_by, label, items, payload, expires_at)
		VALUES ($1, NULLIF($2, 0), $3, $4, $5, $6) RETURNING id`, ws, by, label, items, payload, expires).Scan(&id)
	if err != nil {
		return ParkedSale{}, err
	}
	return s.Get(ctx, ws, id)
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
// that does not exist in the workspace is ErrNotFound.
func (s *ParkedSales) Close(ctx context.Context, ws, id, by int, status string) (ParkedSale, error) {
	if status != ParkedResumed && status != ParkedDiscarded {
		return ParkedSale{}, errors.New("parked sale: bad status " + status)
	}
	var got int
	err := s.repos.DB.QueryRow(ctx, `
		UPDATE parked_sales SET status = $4, closed_by = NULLIF($3, 0), closed_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND status = 'parked' AND expires_at > NOW()
		RETURNING id`, ws, id, by, status).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, gerr := s.Get(ctx, ws, id); gerr != nil {
			return ParkedSale{}, gerr
		}
		return ParkedSale{}, ErrParkedClosed
	}
	if err != nil {
		return ParkedSale{}, err
	}
	return s.Get(ctx, ws, id)
}
