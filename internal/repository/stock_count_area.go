package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// A count can hold several areas of one store, such as Display and Stock
// room (#458). Each area is saved as a draft of its own first, then added to
// an older open count. stock_count_lines keeps the total of the areas, and
// posting works on that alone.

var (
	// ErrAreaNeeded is returned when a count without an area name is added to
	// another one.
	ErrAreaNeeded = errors.New("name the area that was counted")
	// ErrCannotJoin is returned when the count to add to is no longer an open
	// shelf count, or is not older than the one being added.
	ErrCannotJoin = errors.New("that count can't take another area")
	// ErrTooManyAreas is returned past maxCountAreas.
	ErrTooManyAreas = errors.New("too many areas in one count")
	// ErrLastArea is returned when removing a count's only area.
	ErrLastArea = errors.New("a count needs at least one area")
)

// ErrAreaCounted is returned when the area already has a number for a product
// in the count. Adding them would count one shelf twice.
type ErrAreaCounted struct {
	Area, Product string // the first product by name
	Products      int
}

func (e *ErrAreaCounted) Error() string {
	return fmt.Sprintf("%s already has a number for %s", e.Area, e.Product)
}

const (
	maxCountAreas = 50
	maxAreaName   = 60
	// firstArea names what was counted before the count had areas.
	firstArea = "Counted first"
)

// CleanArea is an area's name as it is stored: one line of up to 60
// characters, "" for none.
func CleanArea(name string) string {
	name = strings.ReplaceAll(strings.ToValidUTF8(name, ""), "\x00", "")
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > maxAreaName {
		name = strings.TrimSpace(string(r[:maxAreaName]))
	}
	return name
}

// nameArea makes all of a count's lines one area of it.
func nameArea(ctx context.Context, tx pgx.Tx, countID int, name string) error {
	if _, err := tx.Exec(ctx, `
		WITH a AS (
			INSERT INTO stock_count_areas (count_id, name, counted_by, counted_at)
			SELECT id, $2::text, created_email, created_at FROM stock_counts WHERE id = $1
			RETURNING id)
		INSERT INTO stock_count_area_lines (area_id, product_id, counted, expected, last_movement_id, counted_at, unsure)
		SELECT a.id, l.product_id, l.counted, l.expected, l.last_movement_id, l.counted_at, l.unsure
		FROM a, stock_count_lines l WHERE l.count_id = $1 ORDER BY l.product_id`, countID, name); err != nil {
		return fmt.Errorf("name count area: %w", err)
	}
	return nil
}

// totalAreas makes a count's lines the totals of its areas. A product is
// compared with the stock there was when the first of its areas was counted,
// so whatever moved between two areas is asked about before posting.
func totalAreas(ctx context.Context, tx pgx.Tx, countID int) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM stock_count_lines l WHERE l.count_id = $1 AND NOT EXISTS (
			SELECT 1 FROM stock_count_areas a JOIN stock_count_area_lines al ON al.area_id = a.id
			WHERE a.count_id = $1 AND al.product_id = l.product_id)`, countID); err != nil {
		return fmt.Errorf("drop uncounted lines: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO stock_count_lines (count_id, product_id, expected, counted, last_movement_id, counted_at, unsure)
		SELECT c.id, al.product_id,
		       (array_agg(al.expected ORDER BY al.last_movement_id, al.area_id))[1],
		       sum(al.counted)::int, min(al.last_movement_id),
		       -- Never before the count: that means a time the owner gave.
		       GREATEST(min(al.counted_at), c.created_at), bool_or(al.unsure)
		FROM stock_counts c JOIN stock_count_areas a ON a.count_id = c.id
		JOIN stock_count_area_lines al ON al.area_id = a.id
		WHERE c.id = $1
		GROUP BY c.id, al.product_id
		ORDER BY al.product_id
		ON CONFLICT (count_id, product_id) DO UPDATE SET expected = excluded.expected,
			counted = excluded.counted, last_movement_id = excluded.last_movement_id, counted_at = excluded.counted_at, unsure = excluded.unsure`, countID); err != nil {
		return fmt.Errorf("total count areas: %w", err)
	}
	return nil
}

// JoinStockCount adds the areas of the draft from to the older draft into,
// and closes from. area names what from counted, when it has no name yet. An
// area that both have becomes one. When it has a number for the same product
// in both, nothing is changed and the answer is ErrAreaCounted, unless
// replace says that from's numbers are the right ones. Doing it again after
// it is done changes nothing.
func JoinStockCount(ctx context.Context, db StockCountDB, workspaceID, from, into int, area string, replace bool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Both are locked in ID order, and before any product, as posting does.
	rows, err := tx.Query(ctx, `
		SELECT c.id, c.status, c.kind = 'count' AND c.source = '', COALESCE(c.joined_into, 0),
		       (SELECT count(*) FROM stock_count_areas a WHERE a.count_id = c.id)::int
		FROM stock_counts c WHERE c.workspace_id = $1 AND c.id IN ($2, $3) ORDER BY c.id FOR UPDATE OF c`, workspaceID, from, into)
	if err != nil {
		return fmt.Errorf("lock stock counts: %w", err)
	}
	type count struct {
		id, joined, areas int
		status            string
		typed             bool // a shelf count that no file made
	}
	found := map[int]count{}
	var c count
	if _, err := pgx.ForEachRow(rows, []any{&c.id, &c.status, &c.typed, &c.joined, &c.areas}, func() error {
		found[c.id] = c
		return nil
	}); err != nil {
		return fmt.Errorf("lock stock counts: %w", err)
	}
	src, ok := found[from]
	if !ok {
		return ErrNotFound
	}
	if src.joined != 0 && src.joined == into {
		return nil
	}
	if src.status != domain.CountDraft {
		return ErrCountClosed
	}
	dst, ok := found[into]
	if !ok || dst.status != domain.CountDraft || !dst.typed || !src.typed || into >= from {
		return ErrCannotJoin
	}
	if src.areas == 0 {
		area = CleanArea(area)
		if area == "" {
			return ErrAreaNeeded
		}
		if err := nameArea(ctx, tx, from, area); err != nil {
			return err
		}
	}
	if dst.areas == 0 {
		if err := nameArea(ctx, tx, into, firstArea); err != nil {
			return err
		}
	}
	if !replace {
		twice := &ErrAreaCounted{}
		err := tx.QueryRow(ctx, `
			SELECT ta.name, p.name, count(*) OVER ()::int
			FROM stock_count_areas fa JOIN stock_count_area_lines fl ON fl.area_id = fa.id
			JOIN stock_count_areas ta ON ta.count_id = $2 AND lower(ta.name) = lower(fa.name)
			JOIN stock_count_area_lines tl ON tl.area_id = ta.id AND tl.product_id = fl.product_id
			JOIN products p ON p.id = fl.product_id
			WHERE fa.count_id = $1 ORDER BY lower(p.name), p.id LIMIT 1`, from, into).Scan(&twice.Area, &twice.Product, &twice.Products)
		if err == nil {
			return twice
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check counted areas: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO stock_count_area_lines (area_id, product_id, counted, expected, last_movement_id, counted_at, unsure)
		SELECT ta.id, fl.product_id, fl.counted, fl.expected, fl.last_movement_id, fl.counted_at, fl.unsure
		FROM stock_count_areas fa JOIN stock_count_area_lines fl ON fl.area_id = fa.id
		JOIN stock_count_areas ta ON ta.count_id = $2 AND lower(ta.name) = lower(fa.name)
		WHERE fa.count_id = $1 ORDER BY ta.id, fl.product_id
		ON CONFLICT (area_id, product_id) DO UPDATE SET counted = excluded.counted, expected = excluded.expected,
			last_movement_id = excluded.last_movement_id, counted_at = excluded.counted_at, unsure = excluded.unsure`, from, into); err != nil {
		return fmt.Errorf("add to counted area: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stock_count_areas ta SET counted_by = concat_ws(', ', NULLIF(ta.counted_by, ''), fa.counted_by)
		FROM stock_count_areas fa
		WHERE fa.count_id = $1 AND ta.count_id = $2 AND lower(ta.name) = lower(fa.name)
		  AND fa.counted_by <> '' AND strpos(ta.counted_by, fa.counted_by) = 0`, from, into); err != nil {
		return fmt.Errorf("note who counted: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stock_count_areas fa SET count_id = $2
		WHERE fa.count_id = $1 AND NOT EXISTS (
			SELECT 1 FROM stock_count_areas ta WHERE ta.count_id = $2 AND lower(ta.name) = lower(fa.name))`, from, into); err != nil {
		return fmt.Errorf("add count areas: %w", err)
	}
	var areas int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM stock_count_areas WHERE count_id = $1`, into).Scan(&areas); err != nil {
		return fmt.Errorf("count areas: %w", err)
	}
	if areas > maxCountAreas {
		return ErrTooManyAreas
	}
	if err := totalAreas(ctx, tx, into); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE stock_counts SET status = 'discarded', joined_into = $2 WHERE id = $1`, from, into); err != nil {
		return fmt.Errorf("close added count: %w", err)
	}
	return tx.Commit(ctx)
}

// RemoveCountArea takes one area and its numbers out of a draft.
func RemoveCountArea(ctx context.Context, db StockCountDB, workspaceID, id int, area int64) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM stock_counts WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, id, workspaceID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock stock count: %w", err)
	}
	if status != domain.CountDraft {
		return ErrCountClosed
	}
	tag, err := tx.Exec(ctx, `DELETE FROM stock_count_areas WHERE id = $2 AND count_id = $1`, id, area)
	if err != nil {
		return fmt.Errorf("remove count area: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil // removed already
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM stock_count_areas WHERE count_id = $1`, id).Scan(&left); err != nil {
		return fmt.Errorf("count areas: %w", err)
	}
	if left == 0 {
		return ErrLastArea
	}
	if err := totalAreas(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readAreas fills in a count's areas, and for each line what every area
// held of it.
func readAreas(ctx context.Context, db StockCountDB, c *domain.StockCount) error {
	rows, err := db.Query(ctx, `
		SELECT a.id, a.name, a.counted_by, a.counted_at, al.product_id, al.counted, al.last_movement_id, COALESCE(al.unsure, false)
		FROM stock_count_areas a LEFT JOIN stock_count_area_lines al ON al.area_id = a.id
		WHERE a.count_id = $1 ORDER BY a.id, al.product_id`, c.ID)
	if err != nil {
		return fmt.Errorf("count areas: %w", err)
	}
	at := make(map[int]int, len(c.Lines))
	for i, l := range c.Lines {
		at[l.ProductID] = i
	}
	var a domain.CountArea
	var product, counted *int
	var last *int64
	var unsure bool
	if _, err := pgx.ForEachRow(rows, []any{&a.ID, &a.Name, &a.By, &a.At, &product, &counted, &last, &unsure}, func() error {
		if n := len(c.Areas); n == 0 || c.Areas[n-1].ID != a.ID {
			c.Areas = append(c.Areas, a)
		}
		if product == nil || counted == nil || last == nil {
			return nil
		}
		if i, ok := at[*product]; ok {
			area := &c.Areas[len(c.Areas)-1]
			area.Products++
			area.Units += *counted
			c.Lines[i].Areas = append(c.Lines[i].Areas, domain.CountLineArea{ID: a.ID, Name: a.Name, Counted: *counted, LastMove: *last, Unsure: unsure})
		}
		return nil
	}); err != nil {
		return fmt.Errorf("count areas: %w", err)
	}
	return nil
}

// OpenStockCounts lists workspaceID's drafts that another area can be added
// to, newest first.
func OpenStockCounts(ctx context.Context, db StockCountDB, workspaceID int) ([]domain.StockCount, error) {
	rows, err := db.Query(ctx, `
		SELECT c.id, c.note, c.created_email, c.created_at,
		       ARRAY(SELECT a.name FROM stock_count_areas a WHERE a.count_id = c.id ORDER BY a.id)
		FROM stock_counts c
		WHERE c.workspace_id = $1 AND c.status = 'draft' AND c.kind = 'count' AND c.source = ''
		ORDER BY c.id DESC LIMIT 20`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("open stock counts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c domain.StockCount, err error) {
		var names []string
		err = r.Scan(&c.ID, &c.Note, &c.CreatedEmail, &c.CreatedAt, &names)
		for _, n := range names {
			c.Areas = append(c.Areas, domain.CountArea{Name: n})
		}
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("open stock counts: %w", err)
	}
	return out, nil
}

// packToCount is a pack size that is still found on a shelf: one for sale, or
// one without a price, known from counting but not for sale yet.
const packToCount = `(active OR price = 0)`

// PacksToCount is the packs in use of the given products, smallest first.
func PacksToCount(ctx context.Context, db StockCountDB, workspaceID int, products []CountableProduct) (map[int][]domain.CountPack, error) {
	ids := make([]int64, 0, len(products))
	for _, p := range products {
		ids = append(ids, int64(p.ID))
	}
	rows, err := db.Query(ctx, `
		SELECT product_id, id, name, units FROM product_packs
		WHERE workspace_id = $1 AND product_id = ANY($2) AND `+packToCount+` ORDER BY product_id, units`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("packs to count: %w", err)
	}
	out := map[int][]domain.CountPack{}
	var product int
	var pack domain.CountPack
	if _, err := pgx.ForEachRow(rows, []any{&product, &pack.ID, &pack.Name, &pack.Units}, func() error {
		out[product] = append(out[product], pack)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("packs to count: %w", err)
	}
	return out, nil
}
