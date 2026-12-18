package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrTransfer = errors.New("invalid transfer or insufficient stock at source")

// LocationBalances returns Main and every workspace location in picking order.
// Only show a breakdown for the same product version as the displayed total.
func LocationBalances(ctx context.Context, pool *pgxpool.Pool, p domain.Product) ([]domain.StockLocation, error) {
	rows, err := pool.Query(ctx, `SELECT coalesce(l.id,0),coalesce(l.name,'Main'),coalesce(s.quantity,0)
 FROM products p LEFT JOIN stock_locations l ON l.workspace_id=p.workspace_id
 LEFT JOIN location_stock s ON s.workspace_id=p.workspace_id AND s.product_id=p.id AND s.location_id=l.id
 WHERE p.workspace_id=$1 AND p.id=$2 AND p.updated_at=$3 ORDER BY l.id`, p.WorkspaceID, p.ID, p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.StockLocation{{Name: "Main", Quantity: p.StockQuantity}}
	found := false
	for rows.Next() {
		found = true
		var loc domain.StockLocation
		if err := rows.Scan(&loc.ID, &loc.Name, &loc.Quantity); err != nil {
			return nil, err
		}
		if loc.ID != 0 {
			out[0].Quantity -= loc.Quantity
			out = append(out, loc)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrEditConflict
	}
	return out, nil
}

type Transfer struct {
	From, To    int64
	NewLocation string
	Quantity    int
	Version     time.Time
}

// TransferStock serializes against sales and counts. The version also prevents
// a form retry from repeating a transfer.
func TransferStock(ctx context.Context, pool *pgxpool.Pool, ws, id int, t Transfer, by domain.User) error {
	name := strings.Join(strings.Fields(t.NewLocation), " ")
	if t.Quantity <= 0 || t.Quantity > 2147483647 || t.From < 0 || t.To < 0 || utf8.RuneCountInString(name) > 80 || strings.EqualFold(name, "Main") || (name != "" && t.To != 0) || (name == "" && t.From == t.To) {
		return ErrTransfer
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Lock the workspace before the product, as a sale does (#544). The
	// event and new-location rows below reference the workspace, so their
	// key-share lock would otherwise wait on a sale that holds the workspace
	// and waits on this product: a deadlock that fails one of the two.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id=$1 FOR KEY SHARE`, ws); err != nil {
		return err
	}
	var total int
	var version time.Time
	err = tx.QueryRow(ctx, `SELECT stock_quantity,updated_at FROM products WHERE workspace_id=$1 AND id=$2 FOR UPDATE`, ws, id).Scan(&total, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !version.Equal(t.Version) {
		return ErrEditConflict
	}
	if name != "" {
		err = tx.QueryRow(ctx, `INSERT INTO stock_locations(workspace_id,name) VALUES($1,$2) ON CONFLICT DO NOTHING RETURNING id`, ws, name).Scan(&t.To)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDuplicate
		}
		if err != nil {
			return err
		}
	}
	labels := map[int64]string{0: "Main"}
	for _, location := range []int64{t.From, t.To} {
		if location == 0 {
			continue
		}
		var label string
		err = tx.QueryRow(ctx, `SELECT name FROM stock_locations WHERE workspace_id=$1 AND id=$2`, ws, location).Scan(&label)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTransfer
		}
		if err != nil {
			return err
		}
		labels[location] = label
	}
	if t.From == 0 {
		var allocated int
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(quantity),0) FROM location_stock WHERE workspace_id=$1 AND product_id=$2`, ws, id).Scan(&allocated); err != nil {
			return err
		}
		if total-allocated < t.Quantity {
			return ErrTransfer
		}
	} else {
		tag, err := tx.Exec(ctx, `UPDATE location_stock SET quantity=quantity-$4 WHERE workspace_id=$1 AND product_id=$2 AND location_id=$3 AND quantity >= $4`, ws, id, t.From, t.Quantity)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrTransfer
		}
	}
	if t.To != 0 {
		_, err = tx.Exec(ctx, `INSERT INTO location_stock(workspace_id,product_id,location_id,quantity) VALUES($1,$2,$3,$4)
 ON CONFLICT(workspace_id,product_id,location_id) DO UPDATE SET quantity=location_stock.quantity+excluded.quantity`, ws, id, t.To, t.Quantity)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE products SET updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE workspace_id=$1 AND id=$2`, ws, id)
	if err != nil {
		return err
	}
	if err := logEvents(ctx, tx, ws, id, by, fmt.Sprintf("Transferred %d from %s to %s", t.Quantity, labels[t.From], labels[t.To])); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
