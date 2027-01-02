package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrNothingToUndo is returned when a count changed nothing that can
	// still be put back.
	ErrNothingToUndo = errors.New("nothing to undo")
	// ErrCountNotPosted is returned when undoing a draft or an undo.
	ErrCountNotPosted = errors.New("only a posted count can be undone")
	// ErrUndoChanged is returned when undoing would do something else than
	// the page the owner confirmed said.
	ErrUndoChanged = errors.New("what the undo would do has changed")
)

// CountProducts lists all of workspaceID's products, with their codes and
// the packs in use, for matching a counted file.
func CountProducts(ctx context.Context, db StockCountDB, workspaceID int) ([]domain.CountProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT p.id, p.name, COALESCE(p.sku, ''), COALESCE(p.unit, ''), COALESCE(p.category, ''), `+countableStatus+`, p.stock_quantity, `+neverCounted("$1")+`, NOT p.track_stock, `+lastMove+`
		FROM products p WHERE p.workspace_id = $1 ORDER BY lower(p.name), p.id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("products to count: %w", err)
	}
	var out []domain.CountProduct
	at := map[int]int{}
	var p domain.CountProduct
	if _, err := pgx.ForEachRow(rows, []any{&p.ID, &p.Name, &p.SKU, &p.Unit, &p.Category, &p.Active, &p.Stock, &p.NotCounted, &p.MadeToOrder, &p.LastMove}, func() error {
		at[p.ID] = len(out)
		out = append(out, p)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("products to count: %w", err)
	}
	var product int
	var pack domain.CountPack
	if rows, err = db.Query(ctx, `SELECT product_id, id, name, units FROM product_packs
		WHERE workspace_id = $1 AND `+packToCount+` ORDER BY product_id, units`, workspaceID); err != nil {
		return nil, fmt.Errorf("packs to count: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&product, &pack.ID, &pack.Name, &pack.Units}, func() error {
		if i, ok := at[product]; ok {
			out[i].Packs = append(out[i].Packs, pack)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("packs to count: %w", err)
	}
	var code domain.CountCode
	if rows, err = db.Query(ctx, `SELECT product_id, COALESCE(pack_id, 0), code, kind = 'sku' FROM product_codes
		WHERE workspace_id = $1 ORDER BY id`, workspaceID); err != nil {
		return nil, fmt.Errorf("codes to count: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&product, &code.PackID, &code.Code, &code.SKU}, func() error {
		if i, ok := at[product]; ok {
			out[i].Codes = append(out[i].Codes, code)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("codes to count: %w", err)
	}
	return out, nil
}

// LeaveOutRecounted takes the products that were counted again since out of
// a draft, so the rest can be posted, and notes them on it. It returns how
// many there were.
func LeaveOutRecounted(ctx context.Context, db StockCountDB, workspaceID, id int) (int, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var status, kind string
	err = tx.QueryRow(ctx, `SELECT status, kind FROM stock_counts WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, id, workspaceID).Scan(&status, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("lock stock count: %w", err)
	}
	if status != domain.CountDraft {
		return 0, ErrCountClosed
	}
	if kind != domain.CountShelf {
		return 0, nil
	}
	lines, err := readLines(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	var out []domain.StockCountLine
	for _, l := range lines {
		if l.CountedSince {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return 0, nil
	}
	why := func(domain.StockCountLine) string { return "Counted again since, so the newer count stays." }
	if err := leaveOut(ctx, tx, id, out, why); err != nil {
		return 0, err
	}
	return len(out), tx.Commit(ctx)
}

// leaveOut takes lines out of a count that tx has locked, and notes them on
// it with the reason.
func leaveOut(ctx context.Context, tx pgx.Tx, id int, lines []domain.StockCountLine, why func(domain.StockCountLine) string) error {
	var stored []byte
	if err := tx.QueryRow(ctx, `SELECT left_out FROM stock_counts WHERE id = $1`, id).Scan(&stored); err != nil {
		return fmt.Errorf("stock count left out: %w", err)
	}
	var left domain.CountLeftOut
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &left); err != nil {
			return fmt.Errorf("stock count left out: %w", err)
		}
	}
	ids := make([]int64, 0, len(lines))
	for _, l := range lines {
		ids = append(ids, int64(l.ProductID))
		left.Rows = append(left.Rows, domain.CountProblem{Code: l.SKU, Name: l.Name, Number: fmt.Sprint(l.Counted), Why: why(l)})
	}
	b, err := json.Marshal(left)
	if err != nil {
		return fmt.Errorf("stock count left out: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM stock_count_lines WHERE count_id = $1 AND product_id = ANY($2)`, id, ids); err != nil {
		return fmt.Errorf("leave out of count: %w", err)
	}
	// Or the next area added to the count would bring them back.
	if _, err := tx.Exec(ctx, `DELETE FROM stock_count_area_lines al USING stock_count_areas a
		WHERE a.id = al.area_id AND a.count_id = $1 AND al.product_id = ANY($2)`, id, ids); err != nil {
		return fmt.Errorf("leave out of count areas: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE stock_counts SET left_out = $2::jsonb WHERE id = $1`, id, string(b)); err != nil {
		return fmt.Errorf("leave out of count: %w", err)
	}
	return nil
}

// undoSQL is what undoing a posted count would do now. A product whose stock
// was set by a newer count is left alone: that count saw the shelf after this
// one, and putting back a difference would make it wrong. So is one that has
// since sold what would be taken away, and one that no longer keeps stock.
const undoSQL = `
	SELECT l.product_id, p.name, COALESCE(p.sku, ''), p.stock_quantity, -l.applied_change,
	       CASE WHEN NOT p.track_stock
	            THEN 'Made to order now, so it has no stock to put back.'
	            WHEN EXISTS (SELECT 1 FROM stock_movements m WHERE m.product_id = l.product_id
	                         AND m.id > l.movement_id AND m.reason = 'counted' AND NOT m.undone)
	              OR EXISTS (SELECT 1 FROM stock_count_lines nl JOIN stock_counts nc ON nc.id = nl.count_id
	                         WHERE nl.product_id = l.product_id AND nl.count_id <> l.count_id
	                           AND nc.kind = 'count' AND nc.status = 'posted' AND nc.posted_at > c.posted_at
	                           AND NOT EXISTS (SELECT 1 FROM stock_counts nu WHERE nu.undoes = nc.id))
	            THEN 'Counted again since, so the newer count stays.'
	            WHEN p.stock_quantity - l.applied_change < 0
	            THEN 'Only ' || p.stock_quantity || ' left, fewer than this count added.'
	            ELSE '' END
	FROM stock_count_lines l
	JOIN stock_counts c ON c.id = l.count_id
	JOIN products p ON p.id = l.product_id
	WHERE l.count_id = $1 AND c.workspace_id = $2 AND l.applied_change <> 0 AND l.movement_id IS NOT NULL
	ORDER BY lower(p.name), l.product_id`

// PlanUndo is what undoing a posted count would do, without doing it.
func PlanUndo(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, workspaceID, id int) ([]domain.UndoLine, error) {
	rows, err := q.Query(ctx, undoSQL, id, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("plan undo: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (l domain.UndoLine, err error) {
		err = r.Scan(&l.ProductID, &l.Name, &l.SKU, &l.Current, &l.Change, &l.Left)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("plan undo: %w", err)
	}
	return out, nil
}

// UndoSeen identifies what a plan does: which products are put back, by how
// much, and which are left alone. The page sends back the one it showed. A
// sale in between that changes neither keeps it the same.
func UndoSeen(plan []domain.UndoLine) string {
	h := sha256.New()
	for _, l := range plan {
		fmt.Fprintf(h, "%d %d %t\n", l.ProductID, l.Change, l.Left != "")
	}
	return hex.EncodeToString(h.Sum(nil))
}

// UndoneZeros is how many products a posted count found at 0 without a
// change. Undoing it takes that back too: one that nobody else counted says
// "not counted yet" again.
func UndoneZeros(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID, id int) (int, error) {
	var n int
	err := q.QueryRow(ctx, `
		SELECT count(*) FROM stock_count_lines l JOIN stock_counts c ON c.id = l.count_id
		JOIN products p ON p.id = l.product_id AND p.track_stock
		WHERE c.id = $1 AND c.workspace_id = $2 AND c.kind = 'count' AND l.counted = 0 AND l.applied_change = 0`, id, workspaceID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("zeros to undo: %w", err)
	}
	return n, nil
}

// UndoStockCount puts back what a posted count changed, with opposite stock
// movements: the count and its movements stay. It returns the count that
// records the undo, the same one when it was already undone. seen is the
// UndoSeen of the plan the owner confirmed: with another one now, nothing is
// changed and the answer is ErrUndoChanged.
func UndoStockCount(ctx context.Context, db StockCountDB, workspaceID, id int, seen string, by domain.User) (int, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := shareWorkspace(ctx, tx, workspaceID); err != nil {
		return 0, err
	}
	var status, kind string
	err = tx.QueryRow(ctx, `SELECT status, kind FROM stock_counts WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, id, workspaceID).Scan(&status, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("lock stock count: %w", err)
	}
	if status != domain.CountPosted || kind == domain.CountUndo {
		return 0, ErrCountNotPosted
	}
	var undo int
	err = tx.QueryRow(ctx, `SELECT id FROM stock_counts WHERE undoes = $1`, id).Scan(&undo)
	if err == nil {
		return undo, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("find undo: %w", err)
	}
	if err := lockCounted(ctx, tx, id); err != nil {
		return 0, err
	}
	plan, err := PlanUndo(ctx, tx, workspaceID, id)
	if err != nil {
		return 0, err
	}
	var left domain.CountLeftOut
	var changes []stockChange
	var ids []int64
	var expected, applied []int32
	for _, l := range plan {
		if l.Left != "" {
			left.Rows = append(left.Rows, domain.CountProblem{Code: l.SKU, Name: l.Name, Why: l.Left})
			continue
		}
		changes = append(changes, stockChange{ProductID: l.ProductID, Change: l.Change, Note: fmt.Sprintf("Undo of stock count #%d", id)})
		ids, expected, applied = append(ids, int64(l.ProductID)), append(expected, int32(l.Current)), append(applied, int32(l.Change))
	}
	zeros, err := UndoneZeros(ctx, tx, workspaceID, id)
	if err != nil {
		return 0, err
	}
	if len(changes) == 0 && zeros == 0 {
		return 0, ErrNothingToUndo
	}
	if UndoSeen(plan) != seen {
		return 0, ErrUndoChanged
	}
	movements, err := moveStockMany(ctx, tx, workspaceID, changes, domain.StockCorrection, by)
	if err != nil {
		return 0, err
	}
	b, err := json.Marshal(left)
	if err != nil {
		return 0, fmt.Errorf("undo left out: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO stock_counts (workspace_id, status, note, created_by, created_email, posted_by, posted_email, posted_at, kind, undoes, left_out)
		VALUES ($1, 'posted', $2, $3, $4, $3, $4, NOW(), 'undo', $5, NULLIF($6::jsonb, '{}'::jsonb)) RETURNING id`,
		workspaceID, fmt.Sprintf("Undo of #%d", id), nullIfZero(by.ID), by.Email, id, string(b)).Scan(&undo); err != nil {
		return 0, fmt.Errorf("record undo: %w", err)
	}
	moved := make([]int64, len(ids))
	for i, p := range ids {
		moved[i] = movements[int(p)]
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO stock_count_lines (count_id, product_id, expected, counted, last_movement_id, applied_change, movement_id)
		SELECT $1, c.id, c.expected, c.expected + c.change, c.movement - 1, c.change, c.movement
		FROM unnest($2::bigint[], $3::int[], $4::int[], $5::bigint[]) AS c(id, expected, change, movement)`,
		undo, ids, expected, applied, moved); err != nil {
		return 0, fmt.Errorf("record undo lines: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stock_movements m SET undone = true FROM stock_count_lines l
		WHERE l.count_id = $1 AND l.product_id = ANY($2) AND m.id = l.movement_id`, id, ids); err != nil {
		return 0, fmt.Errorf("mark undone: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE stock_movements SET undone = true WHERE id = ANY($1)`, moved); err != nil {
		return 0, fmt.Errorf("mark undone: %w", err)
	}
	return undo, tx.Commit(ctx)
}
