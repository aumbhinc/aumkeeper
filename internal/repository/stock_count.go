package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrCountClosed is returned when posting or changing a count that was
	// already posted or discarded. Posting twice never moves stock twice.
	ErrCountClosed = errors.New("stock count is already posted or discarded")
	// ErrCountNeedsDecision is returned when stock moved after a product
	// was counted and the manager has not chosen how to apply the count.
	ErrCountNeedsDecision = errors.New("choose how to apply counts for products that changed")
)

// ErrCountStale is returned when another count was posted for a product
// after it was counted here: it must be recounted.
type ErrCountStale struct{ Product string }

func (e *ErrCountStale) Error() string { return e.Product + " was counted again since; recount it" }

// StockCountDB is the database access stock counts need.
type StockCountDB interface {
	Begin(context.Context) (pgx.Tx, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// CountableProduct is a product offered on the count form.
type CountableProduct struct {
	ID        int
	Name, SKU string
	Unit      string
	Stock     int
}

// CountableProducts lists workspaceID's active products by name.
func CountableProducts(ctx context.Context, db StockCountDB, workspaceID int) ([]CountableProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT id, name, COALESCE(sku, ''), COALESCE(unit, ''), stock_quantity
		FROM products WHERE workspace_id = $1 AND status = 'active' AND track_stock
		ORDER BY lower(name), id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("countable products: %w", err)
	}
	defer rows.Close()
	var out []CountableProduct
	for rows.Next() {
		var p CountableProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.SKU, &p.Unit, &p.Stock); err != nil {
			return nil, fmt.Errorf("scan countable product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LatestStockMovement is the workspace's newest stock movement, 0 with
// none. The count form carries it so that a count knows what moved while
// the person was counting.
func LatestStockMovement(ctx context.Context, db StockCountDB, workspaceID int) (int64, error) {
	var id int64
	err := db.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM stock_movements WHERE workspace_id = $1`, workspaceID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("latest stock movement: %w", err)
	}
	return id, nil
}

// CreateStockCount saves a draft count of the given products (product ID
// → counted quantity). since is LatestStockMovement from when the count
// form was opened: each product's expected stock is what it was then, so a
// sale or delivery made while counting shows up as a change to decide on.
// A negative since snapshots stock as it is now. A repeated form (same
// token) returns the first count.
func CreateStockCount(ctx context.Context, db StockCountDB, workspaceID int, counted map[int]int, note, token string, since int64, by domain.User) (int, error) {
	if len(counted) == 0 {
		return 0, errors.New("no products counted")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int
	err = tx.QueryRow(ctx, `
		INSERT INTO stock_counts (workspace_id, note, created_by, created_email, client_token)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		workspaceID, note, nullIfZero(by.ID), by.Email, token).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		tx.Rollback(ctx)
		err := db.QueryRow(ctx, `SELECT id FROM stock_counts WHERE workspace_id = $1 AND client_token = $2`, workspaceID, token).Scan(&id)
		return id, err
	}
	if err != nil {
		return 0, fmt.Errorf("create stock count: %w", err)
	}
	ids := make([]int, 0, len(counted))
	for pid := range counted {
		ids = append(ids, pid)
	}
	sort.Ints(ids)
	for _, pid := range ids {
		tag, err := tx.Exec(ctx, `
			INSERT INTO stock_count_lines (count_id, product_id, expected, counted, last_movement_id)
			SELECT $1, p.id,
			       p.stock_quantity - COALESCE((SELECT sum(m.change) FROM stock_movements m
			           WHERE m.product_id = p.id AND $5::bigint >= 0 AND m.id > $5::bigint), 0), $4,
			       COALESCE((SELECT max(m.id) FROM stock_movements m
			           WHERE m.product_id = p.id AND ($5::bigint < 0 OR m.id <= $5::bigint)), 0)
			FROM products p WHERE p.id = $2 AND p.workspace_id = $3 AND p.status = 'active' AND p.track_stock`,
			id, pid, workspaceID, counted[pid], since)
		if err != nil {
			return 0, fmt.Errorf("add count line: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return 0, ErrNotFound
		}
	}
	return id, tx.Commit(ctx)
}

// linesSQL reads a count's lines with what happened to each product since
// it was counted.
const linesSQL = `
	SELECT l.product_id, p.name, COALESCE(p.sku, ''), COALESCE(p.unit, ''), l.expected, l.counted, l.counted_at,
	       p.stock_quantity,
	       COALESCE(SUM(m.change), 0)::int, COUNT(m.id)::int,
	       -- A newer count that matched wrote no movement, so also look for
	       -- a later count of this product that was posted (#1480). One
	       -- that found the same number agrees with it (#1650), if nothing
	       -- moved since this line was counted and the stock is that
	       -- number: then posting this line changes nothing.
	       COALESCE(bool_or(m.reason = 'counted'), false) OR EXISTS (
	           SELECT 1 FROM stock_count_lines nl JOIN stock_counts nc ON nc.id = nl.count_id
	           WHERE nl.product_id = l.product_id AND nl.count_id <> l.count_id
	             AND nc.status = 'posted' AND nl.counted_at > l.counted_at
	             AND (nl.counted <> l.counted OR COUNT(m.id) > 0 OR p.stock_quantity <> l.counted)),
	       l.applied_change
	FROM stock_count_lines l
	JOIN products p ON p.id = l.product_id
	LEFT JOIN stock_movements m ON m.product_id = l.product_id AND m.id > l.last_movement_id
	     AND (l.movement_id IS NULL OR m.id < l.movement_id)
	WHERE l.count_id = $1
	GROUP BY l.count_id, l.product_id, p.name, p.sku, p.unit, l.expected, l.counted, l.counted_at, p.stock_quantity, l.applied_change
	ORDER BY lower(p.name), l.product_id`

func readLines(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, countID int) ([]domain.StockCountLine, error) {
	rows, err := q.Query(ctx, linesSQL, countID)
	if err != nil {
		return nil, fmt.Errorf("count lines: %w", err)
	}
	defer rows.Close()
	var out []domain.StockCountLine
	for rows.Next() {
		var l domain.StockCountLine
		if err := rows.Scan(&l.ProductID, &l.Name, &l.SKU, &l.Unit, &l.Expected, &l.Counted, &l.CountedAt,
			&l.Current, &l.MovedSince, &l.MovesSince, &l.CountedSince, &l.AppliedChange); err != nil {
			return nil, fmt.Errorf("scan count line: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// GetStockCount returns one of workspaceID's counts with its lines.
func GetStockCount(ctx context.Context, db StockCountDB, workspaceID, id int) (domain.StockCount, error) {
	var c domain.StockCount
	err := db.QueryRow(ctx, `
		SELECT id, status, note, created_email, created_at, posted_email, posted_at
		FROM stock_counts WHERE id = $1 AND workspace_id = $2`, id, workspaceID).
		Scan(&c.ID, &c.Status, &c.Note, &c.CreatedEmail, &c.CreatedAt, &c.PostedEmail, &c.PostedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, fmt.Errorf("stock count: %w", err)
	}
	c.Lines, err = readLines(ctx, db, id)
	return c, err
}

// PostStockCount applies a draft count as 'counted' stock movements, in one
// transaction. For a product whose stock moved after it was counted,
// decisions[productID] must say whether to keep those changes
// (CountKeepChanges: apply only the difference) or set stock to exactly
// the count (CountExact). A count that is already posted gets
// ErrCountClosed and moves nothing.
func PostStockCount(ctx context.Context, db StockCountDB, workspaceID, id int, decisions map[int]string, by domain.User) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := shareWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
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
	// Lock the products (in ID order) before reading what moved since.
	if _, err := tx.Exec(ctx, `
		SELECT p.id FROM products p JOIN stock_count_lines l ON l.product_id = p.id
		WHERE l.count_id = $1 ORDER BY p.id FOR UPDATE OF p`, id); err != nil {
		return fmt.Errorf("lock products: %w", err)
	}
	lines, err := readLines(ctx, tx, id)
	if err != nil {
		return err
	}
	for _, l := range lines {
		// A product switched to made to order after it was counted has no
		// stock to correct: its line is kept and changes nothing (#1158).
		var tracked bool
		if err := tx.QueryRow(ctx, `SELECT track_stock FROM products WHERE id = $1`, l.ProductID).Scan(&tracked); err != nil {
			return fmt.Errorf("read stock tracking: %w", err)
		}
		if !tracked {
			if _, err := tx.Exec(ctx, `UPDATE stock_count_lines SET applied_change = 0 WHERE count_id = $1 AND product_id = $2`, id, l.ProductID); err != nil {
				return fmt.Errorf("record applied count: %w", err)
			}
			continue
		}
		if l.CountedSince {
			return &ErrCountStale{Product: l.Name}
		}
		change := l.Variance()
		if l.Changed() {
			switch decisions[l.ProductID] {
			case domain.CountKeepChanges:
			case domain.CountExact:
				change = l.Counted - l.Current
			default:
				return ErrCountNeedsDecision
			}
		}
		var movement *int64
		if change != 0 {
			note := fmt.Sprintf("Stock count #%d: counted %d, expected %d", id, l.Counted, l.Expected)
			if _, err := moveStock(ctx, tx, workspaceID, l.ProductID, change, domain.StockCounted, note, 0, by); err != nil {
				return err
			}
			var mid int64
			if err := tx.QueryRow(ctx, `SELECT max(id) FROM stock_movements WHERE product_id = $1`, l.ProductID).Scan(&mid); err != nil {
				return fmt.Errorf("find movement: %w", err)
			}
			movement = &mid
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_count_lines SET applied_change = $3, movement_id = $4 WHERE count_id = $1 AND product_id = $2`,
			id, l.ProductID, change, movement); err != nil {
			return fmt.Errorf("record applied count: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stock_counts SET status = 'posted', posted_by = $2, posted_email = $3, posted_at = NOW() WHERE id = $1`,
		id, nullIfZero(by.ID), by.Email); err != nil {
		return fmt.Errorf("post stock count: %w", err)
	}
	return tx.Commit(ctx)
}

// DiscardStockCount closes a draft without changing stock.
func DiscardStockCount(ctx context.Context, db StockCountDB, workspaceID, id int) error {
	var status string
	err := db.QueryRow(ctx, `
		UPDATE stock_counts SET status = CASE WHEN status = 'draft' THEN 'discarded' ELSE status END
		WHERE id = $1 AND workspace_id = $2 RETURNING status`, id, workspaceID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("discard stock count: %w", err)
	}
	if status == domain.CountPosted {
		return ErrCountClosed
	}
	return nil
}

// StockCountSummary is a count in the recent list.
type StockCountSummary struct {
	ID         int
	Status     string
	CreatedAt  time.Time
	By         string
	Products   int
	Difference int // sum of counted − expected
}

// RecentStockCounts lists workspaceID's latest counts, open drafts first so
// that counts posted since never push unfinished work off the list.
func RecentStockCounts(ctx context.Context, db StockCountDB, workspaceID, limit int) ([]StockCountSummary, error) {
	rows, err := db.Query(ctx, `
		SELECT c.id, c.status, c.created_at, c.created_email, COUNT(l.product_id)::int,
		       COALESCE(SUM(l.counted - l.expected), 0)::int
		FROM stock_counts c LEFT JOIN stock_count_lines l ON l.count_id = c.id
		WHERE c.workspace_id = $1
		GROUP BY c.id ORDER BY (c.status = 'draft') DESC, c.id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("recent stock counts: %w", err)
	}
	defer rows.Close()
	var out []StockCountSummary
	for rows.Next() {
		var s StockCountSummary
		if err := rows.Scan(&s.ID, &s.Status, &s.CreatedAt, &s.By, &s.Products, &s.Difference); err != nil {
			return nil, fmt.Errorf("scan stock count: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ClosedCountTokens returns the form tokens of workspaceID's latest posted
// or discarded counts, so a device can drop the numbers it kept for them.
func ClosedCountTokens(ctx context.Context, db StockCountDB, workspaceID, limit int) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT client_token FROM stock_counts
		WHERE workspace_id = $1 AND status <> 'draft' AND client_token <> ''
		ORDER BY id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("closed count tokens: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
