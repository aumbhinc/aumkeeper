package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrCountUnsure is returned when posting a count with numbers that the
// person who counted was not sure of.
type ErrCountUnsure struct {
	Product  string // the first of them
	Products int
}

func (e *ErrCountUnsure) Error() string { return e.Product + " must be counted again" }

// markUnsure notes which of a new draft's numbers are not sure.
func markUnsure(ctx context.Context, tx pgx.Tx, countID int, products []int) error {
	ids := make([]int64, len(products))
	for i, p := range products {
		ids[i] = int64(p)
	}
	if _, err := tx.Exec(ctx, `UPDATE stock_count_lines SET unsure = true WHERE count_id = $1 AND product_id = ANY($2)`, countID, ids); err != nil {
		return fmt.Errorf("mark unsure: %w", err)
	}
	return nil
}

// openCount locks one of workspaceID's drafts.
func openCount(ctx context.Context, tx pgx.Tx, workspaceID, id int) error {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM stock_counts WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, id, workspaceID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock stock count: %w", err)
	}
	if status != domain.CountDraft {
		return ErrCountClosed
	}
	return nil
}

// RecheckCount saves a product's number after counting it again, in one area
// of a draft, or in the count itself (area 0) when it has no areas. It is
// sure from then on. What the product is compared with stays, so what moved
// since the first count is still asked about. ErrNotFound when the draft has
// no such number.
func RecheckCount(ctx context.Context, db StockCountDB, workspaceID, id, productID int, area int64, number int) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := openCount(ctx, tx, workspaceID, id); err != nil {
		return err
	}
	var changed int64
	if area > 0 {
		tag, err := tx.Exec(ctx, `
			UPDATE stock_count_area_lines al SET counted = $4, unsure = false FROM stock_count_areas a
			WHERE a.id = al.area_id AND a.count_id = $1 AND a.id = $2 AND al.product_id = $3`, id, area, productID, number)
		if err != nil {
			return fmt.Errorf("recheck count area: %w", err)
		}
		changed = tag.RowsAffected()
		if err := totalAreas(ctx, tx, id); err != nil {
			return err
		}
	} else {
		tag, err := tx.Exec(ctx, `
			UPDATE stock_count_lines SET counted = $3, unsure = false
			WHERE count_id = $1 AND product_id = $2 AND NOT EXISTS (SELECT 1 FROM stock_count_areas a WHERE a.count_id = $1)`, id, productID, number)
		if err != nil {
			return fmt.Errorf("recheck count: %w", err)
		}
		changed = tag.RowsAffected()
	}
	if changed == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// LeaveOutUnsure takes the products with a number nobody is sure of out of a
// draft, and notes them on it. Their stock stays as it is.
func LeaveOutUnsure(ctx context.Context, db StockCountDB, workspaceID, id int) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := openCount(ctx, tx, workspaceID, id); err != nil {
		return err
	}
	lines, err := readLines(ctx, tx, id)
	if err != nil {
		return err
	}
	var out []domain.StockCountLine
	for _, l := range lines {
		if l.Unsure {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return nil
	}
	why := func(domain.StockCountLine) string { return "Not sure of the number, and not counted again." }
	if err := leaveOut(ctx, tx, id, out, why); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// StaffCountsToCheck is how many open counts a member sent that an owner or
// admin has not posted, added to another count or discarded yet.
func StaffCountsToCheck(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID int) (int, error) {
	var n int
	if err := q.QueryRow(ctx, `
		SELECT count(*) FROM stock_counts c
		JOIN workspace_members m ON m.workspace_id = c.workspace_id AND m.user_id = c.created_by AND m.role = 'member'
		WHERE c.workspace_id = $1 AND c.status = 'draft'`, workspaceID).Scan(&n); err != nil {
		return 0, fmt.Errorf("staff counts to check: %w", err)
	}
	return n, nil
}
