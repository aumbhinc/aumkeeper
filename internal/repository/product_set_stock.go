package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrStockMoved is returned by SetStockOnce when the product changed after
// the form was shown, so the total typed may include units sold since. Now
// is the stock at present.
type ErrStockMoved struct{ Now int }

func (e *ErrStockMoved) Error() string { return fmt.Sprintf("stock changed, now %d", e.Now) }

// SetStockOnce is AdjustStock to a total for a submitted form (#1518).
func (r *productRepository) SetStockOnce(ctx context.Context, workspaceID, productID, total int, key string, version time.Time, reason, note string, by domain.User) (domain.StockMovement, error) {
	var none domain.StockMovement
	if !validReceiptKey(key) {
		return none, ErrFormKey
	}
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return none, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// Workspace before product, as a sale locks them (#544).
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return none, fmt.Errorf("lock workspace: %w", err)
	}
	var have int
	var updated time.Time
	var tracked bool
	err = tx.QueryRow(ctx, `SELECT stock_quantity, updated_at, track_stock FROM products WHERE workspace_id = $1 AND id = $2 FOR UPDATE`,
		workspaceID, productID).Scan(&have, &updated, &tracked)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, ErrNotFound
	}
	if err != nil {
		return none, fmt.Errorf("lock product: %w", err)
	}
	if !tracked { // a made-to-order dish has no stock to set (#1158)
		return none, ErrStockNotTracked
	}
	// A repeat of a saved form is answered before the version check: the
	// first save is what changed the product.
	var priorProduct, priorChange, priorBalance int
	var priorReason, priorNote string
	err = tx.QueryRow(ctx, `
		SELECT product_id, change, balance, reason, note FROM stock_movements
		WHERE workspace_id = $1 AND request_key = $2`, workspaceID, key).
		Scan(&priorProduct, &priorChange, &priorBalance, &priorReason, &priorNote)
	switch {
	case err == nil:
		if priorProduct != productID || priorBalance != total || priorReason != reason || priorNote != note {
			return none, ErrFormKeyUsed
		}
		return domain.StockMovement{ProductID: productID, Change: priorChange, Balance: priorBalance, Reason: reason, Note: note, UserEmail: by.Email}, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return none, fmt.Errorf("read stock key: %w", err)
	}
	// Also covers a count that matched: it saved no movement to find above.
	if !version.IsZero() && !updated.Equal(version) {
		return none, &ErrStockMoved{Now: have}
	}
	change := total - have
	if change == 0 {
		if total == 0 {
			if err := countZero(ctx, tx, workspaceID, productID, setToZeroNote(note), by); err != nil {
				return none, err
			}
			if err := tx.Commit(ctx); err != nil {
				return none, fmt.Errorf("commit: %w", err)
			}
		}
		return domain.StockMovement{ProductID: productID, Balance: have, Reason: reason}, nil
	}
	bal, err := moveStockKeyed(ctx, tx, workspaceID, productID, change, reason, note, 0, by, key)
	if err != nil {
		return none, err
	}
	if err := tx.Commit(ctx); err != nil {
		return none, fmt.Errorf("commit: %w", err)
	}
	return domain.StockMovement{ProductID: productID, Change: change, Balance: bal, Reason: reason, Note: note, UserEmail: by.Email}, nil
}
