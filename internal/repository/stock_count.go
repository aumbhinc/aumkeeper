package repository

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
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

// ErrCountUnknown is returned when an adjustment would add to a product that
// nobody has counted: its only count was undone since the file was read.
type ErrCountUnknown struct{ Product string }

func (e *ErrCountUnknown) Error() string { return e.Product + " is not counted yet" }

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
	LastMove  int64 // the newest movement that Stock has in it, 0 with none
	Draft     bool  // not for sale yet
}

// countableStatus is the products p that are on a shelf to count: those for
// sale, and drafts, such as one added while counting that has no price yet.
// A draft is never sold, so counting it puts nothing on sale.
const countableStatus = `p.status IN ('active', 'draft')`

// CountableProducts lists workspaceID's products to count by name.
func CountableProducts(ctx context.Context, db StockCountDB, workspaceID int) ([]CountableProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT p.id, p.name, COALESCE(p.sku, ''), COALESCE(p.unit, ''), p.stock_quantity, `+lastMove+`, p.status = 'draft'
		FROM products p WHERE p.workspace_id = $1 AND `+countableStatus+` AND p.track_stock
		ORDER BY lower(p.name), p.id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("countable products: %w", err)
	}
	defer rows.Close()
	var out []CountableProduct
	for rows.Next() {
		var p CountableProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.SKU, &p.Unit, &p.Stock, &p.LastMove, &p.Draft); err != nil {
			return nil, fmt.Errorf("scan countable product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// lastMove is the newest movement of a product p that a statement sees, as
// it sees the product's stock.
const lastMove = `COALESCE((SELECT max(lm.id) FROM stock_movements lm WHERE lm.product_id = p.id), 0)`

// LatestStockMovement is the workspace's newest stock movement, 0 with
// none. Across products a lower number can still be on its way when a higher
// one is seen, so a count goes by it only for a product without a number of
// its own (StockCountDraft.Seen).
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
	return SaveStockCount(ctx, db, workspaceID, StockCountDraft{Kind: domain.CountShelf, Numbers: counted, Note: note, Token: token, Since: since}, by)
}

// StockCountDraft is a count to save. Numbers are product ID → what was
// counted, or for an adjustment what to add or take away. Since is as for
// CreateStockCount, for products not in Seen; an adjustment has none.
type StockCountDraft struct {
	Kind        string
	Numbers     map[int]int
	Note, Token string
	Since       int64
	// Seen is the LastMove that each product's stock was shown with.
	Seen SeenMoves
	// CountedAt is when the shelf was counted: what moved after it is a
	// change too, whatever Since says; zero means now.
	CountedAt time.Time
	Source    string
	LeftOut   domain.CountLeftOut
	Area      string // where it was counted, or "" (#458)
	Unsure    []int  // the products to count again before posting
}

// SaveStockCount saves a draft in one go, however many products it has.
// ErrNotFound when one is no longer a product to count of the business, or an
// adjustment would now take more than there is.
func SaveStockCount(ctx context.Context, db StockCountDB, workspaceID int, d StockCountDraft, by domain.User) (int, error) {
	if len(d.Numbers) == 0 {
		return 0, errors.New("no products counted")
	}
	leftOut, err := json.Marshal(d.LeftOut)
	if err != nil {
		return 0, fmt.Errorf("stock count left out: %w", err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int
	err = tx.QueryRow(ctx, `
		INSERT INTO stock_counts (workspace_id, note, created_by, created_email, client_token, kind, source, left_out)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8::jsonb, '{}'::jsonb)) RETURNING id`,
		workspaceID, d.Note, nullIfZero(by.ID), by.Email, d.Token, d.Kind, d.Source, string(leftOut)).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		tx.Rollback(ctx)
		err := db.QueryRow(ctx, `SELECT COALESCE(joined_into, id) FROM stock_counts WHERE workspace_id = $1 AND client_token = $2`, workspaceID, d.Token).Scan(&id)
		return id, err
	}
	if err != nil {
		return 0, fmt.Errorf("create stock count: %w", err)
	}
	ids, numbers, seen := make([]int64, 0, len(d.Numbers)), make([]int32, 0, len(d.Numbers)), make([]int64, 0, len(d.Numbers))
	for pid := range d.Numbers {
		ids = append(ids, int64(pid))
	}
	slices.Sort(ids)
	for _, pid := range ids {
		numbers = append(numbers, int32(d.Numbers[int(pid)]))
		last, ok := d.Seen[int(pid)]
		if !ok {
			last = -1
		}
		seen = append(seen, last)
	}
	var countedAt *time.Time
	if !d.CountedAt.IsZero() {
		countedAt = &d.CountedAt
	}
	// Stock a product was added with is not a change since the count: the
	// product was on the shelf, only not yet in AumKeeper.
	tag, err := tx.Exec(ctx, `
		INSERT INTO stock_count_lines (count_id, product_id, expected, counted, last_movement_id, counted_at)
		SELECT $1, x.id, x.expected, CASE WHEN $6 THEN x.expected + x.number ELSE x.number END, x.last, COALESCE($7::timestamptz, NOW())
		FROM (
			SELECT p.id, c.number, b.last,
			       (p.stock_quantity - COALESCE((SELECT sum(m.change) FROM stock_movements m
			           WHERE m.product_id = p.id AND m.id > b.last AND m.reason <> 'opening'), 0))::int AS expected
			FROM unnest($2::bigint[], $4::int[], $8::bigint[]) AS c(id, number, seen)
			JOIN products p ON p.id = c.id
			-- The last movement the count has in it. One product's movements
			-- are numbered in the order they are saved, but a long sale can
			-- carry an earlier time than one saved before it: the first one
			-- after the moment of counting, or too near it to tell, and all
			-- that follow are asked about,
			-- and so is one saved after the stock was read, whatever its time.
			CROSS JOIN LATERAL (
				SELECT GREATEST(COALESCE(max(m.id) FILTER (WHERE m.reason = 'opening'), 0), CASE
					WHEN $7::timestamptz IS NOT NULL THEN LEAST(CASE WHEN c.seen >= 0 THEN c.seen END,
						COALESCE(min(m.id) FILTER (WHERE m.created_at > $7::timestamptz - `+countNear+` AND m.reason <> 'opening') - 1, max(m.id), 0))
					WHEN c.seen >= 0 THEN c.seen
					WHEN $5::bigint < 0 THEN COALESCE(max(m.id), 0)
					ELSE COALESCE(max(m.id) FILTER (WHERE m.id <= $5::bigint), 0) END) AS last
				FROM stock_movements m WHERE m.product_id = p.id) b
			WHERE p.workspace_id = $3 AND `+countableStatus+` AND p.track_stock) x
		WHERE NOT $6 OR x.expected + x.number >= 0
		ORDER BY x.id`, // the order in which everyone locks products
		id, ids, workspaceID, numbers, d.Since, d.Kind == domain.CountAdjustment, countedAt, seen)
	if err != nil {
		return 0, fmt.Errorf("add count lines: %w", err)
	}
	if int(tag.RowsAffected()) != len(ids) {
		return 0, ErrNotFound
	}
	if err := markUnsure(ctx, tx, id, d.Unsure); err != nil {
		return 0, err
	}
	if d.Area != "" {
		if err := nameArea(ctx, tx, id, d.Area); err != nil {
			return 0, err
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
	       COALESCE(bool_or(m.reason = 'counted' AND NOT m.undone AND NOT (l.counted_at < sc.created_at AND m.created_at <= l.counted_at)), false) OR EXISTS (
	           SELECT 1 FROM stock_count_lines nl JOIN stock_counts nc ON nc.id = nl.count_id
	           WHERE nl.product_id = l.product_id AND nl.count_id <> l.count_id
	             AND nc.status = 'posted' AND nc.kind = 'count' AND nl.counted_at > l.counted_at
	             AND NOT EXISTS (SELECT 1 FROM stock_counts nu WHERE nu.undoes = nc.id)
	             AND (nl.counted <> l.counted OR COUNT(m.id) > 0 OR p.stock_quantity <> l.counted)),
	       l.applied_change, p.cost::float8, NOT p.track_stock, GREATEST(l.last_movement_id, MAX(m.id)),
	       -- With a time that the owner gave: about then, not surely after.
	       COUNT(m.id) FILTER (WHERE l.counted_at < sc.created_at AND m.created_at <= l.counted_at)::int,
	       COALESCE(SUM(m.change) FILTER (WHERE l.counted_at < sc.created_at AND m.created_at <= l.counted_at), 0)::int,
	       p.status = 'draft', l.unsure
	FROM stock_count_lines l
	JOIN stock_counts sc ON sc.id = l.count_id
	JOIN products p ON p.id = l.product_id
	LEFT JOIN stock_movements m ON m.product_id = l.product_id AND m.id > l.last_movement_id
	     AND (l.movement_id IS NULL OR m.id < l.movement_id)
	WHERE l.count_id = $1
	GROUP BY l.count_id, l.product_id, p.name, p.sku, p.unit, l.expected, l.counted, l.counted_at, p.stock_quantity, p.cost, p.track_stock, p.status, l.unsure, l.applied_change, l.last_movement_id, sc.created_at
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
			&l.Current, &l.MovedSince, &l.MovesSince, &l.CountedSince, &l.AppliedChange, &l.Cost, &l.MadeToOrder, &l.LastMove, &l.NearMoves, &l.NearMoved, &l.Draft, &l.Unsure); err != nil {
			return nil, fmt.Errorf("scan count line: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// notCounted is for lines that add or take away: a shelf count made since
// doesn't make them out of date.
func notCounted(lines []domain.StockCountLine) {
	for i := range lines {
		lines[i].CountedSince = false
	}
}

// GetStockCount returns one of workspaceID's counts with its lines.
func GetStockCount(ctx context.Context, db StockCountDB, workspaceID, id int) (domain.StockCount, error) {
	var c domain.StockCount
	var leftOut []byte
	err := db.QueryRow(ctx, `
		SELECT c.id, c.status, c.note, c.created_email, c.created_at, c.posted_email, c.posted_at,
		       c.kind, c.source, c.left_out, COALESCE(c.undoes, 0), COALESCE(u.id, 0), COALESCE(c.joined_into, 0)
		FROM stock_counts c LEFT JOIN stock_counts u ON u.undoes = c.id
		WHERE c.id = $1 AND c.workspace_id = $2`, id, workspaceID).
		Scan(&c.ID, &c.Status, &c.Note, &c.CreatedEmail, &c.CreatedAt, &c.PostedEmail, &c.PostedAt,
			&c.Kind, &c.Source, &leftOut, &c.Undoes, &c.UndoneBy, &c.JoinedInto)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, fmt.Errorf("stock count: %w", err)
	}
	if len(leftOut) > 0 {
		if err := json.Unmarshal(leftOut, &c.LeftOut); err != nil {
			return c, fmt.Errorf("stock count left out: %w", err)
		}
	}
	if c.Lines, err = readLines(ctx, db, id); err != nil {
		return c, err
	}
	if err := readAreas(ctx, db, &c); err != nil {
		return c, err
	}
	if c.Kind != domain.CountShelf {
		notCounted(c.Lines)
	}
	if c.Kind == domain.CountAdjustment && c.Status == domain.CountDraft {
		// What posting would do now, not when the file was read.
		for i, l := range c.Lines {
			c.Lines[i].Expected, c.Lines[i].Counted = l.Current, l.Current+l.Variance()
		}
	}
	return c, nil
}

// PostStockCount applies a draft count as 'counted' stock movements, in one
// transaction. For a product whose stock moved after it was counted,
// decisions[productID] must say whether to keep those changes
// (CountKeepChanges: apply only the difference) or set stock to exactly
// the count (CountExact). A count that is already posted gets
// ErrCountClosed and moves nothing.
func PostStockCount(ctx context.Context, db StockCountDB, workspaceID, id int, decisions map[int]string, by domain.User) error {
	return PostStockCountSeen(ctx, db, workspaceID, id, CountDecisions{Each: decisions}, by)
}

// countNear is how long before the time an owner gives a movement may still
// be after the count. The time is typed to the minute, and a movement has
// the time its transaction began: the server ends one that waits a minute.
const countNear = `interval '5 minutes'`

// CountDecisions are the choices for products that moved after they were
// counted: one for a product, or All for those without their own. A product
// that moved after its choice was shown (Seen) is asked about again, so
// nobody decides about a sale they have not seen. A nil Seen checks nothing,
// and then All is not used.
// Near is All for the products that moved about when they were counted: All
// says nothing about those.
type CountDecisions struct {
	Each map[int]string
	All  string
	Near string
	Seen SeenMoves
}

// SeenMoves is the newest stock movement (StockCountLine.LastMove) of each
// product a page asked about. It is kept per product: one product's movements
// get their numbers while it is locked, so in the order they are saved, but
// across products a lower number can be saved after a higher one.
type SeenMoves map[int]int64

// String is s for a form field.
func (s SeenMoves) String() string {
	parts := make([]string, 0, len(s))
	for _, id := range slices.Sorted(maps.Keys(s)) {
		parts = append(parts, fmt.Sprintf("%d.%d", id, s[id]))
	}
	return strings.Join(parts, "-")
}

// ParseSeenMoves reads what String wrote. What can't be read was not seen.
func ParseSeenMoves(v string) SeenMoves {
	s := SeenMoves{}
	for _, part := range strings.Split(v, "-") {
		product, move, _ := strings.Cut(part, ".")
		id, err1 := strconv.Atoi(product)
		n, err2 := strconv.ParseInt(move, 10, 64)
		if err1 == nil && err2 == nil {
			s[id] = n
		}
	}
	return s
}

// PostStockCountSeen is PostStockCount for choices made on a page.
func PostStockCountSeen(ctx context.Context, db StockCountDB, workspaceID, id int, d CountDecisions, by domain.User) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := shareWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
	var status, kind string
	err = tx.QueryRow(ctx, `SELECT status, kind FROM stock_counts WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, id, workspaceID).Scan(&status, &kind)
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
	if err := lockCounted(ctx, tx, id); err != nil {
		return err
	}
	lines, err := readLines(ctx, tx, id)
	if err != nil {
		return err
	}
	unsureErr := &ErrCountUnsure{}
	for _, l := range lines {
		if l.Unsure && !l.MadeToOrder {
			if unsureErr.Products == 0 {
				unsureErr.Product = l.Name
			}
			unsureErr.Products++
		}
	}
	if unsureErr.Products > 0 {
		return unsureErr
	}
	adjust := kind == domain.CountAdjustment
	reason := domain.StockCounted
	if adjust {
		notCounted(lines)
		reason = domain.StockCorrection
		var name string
		err := tx.QueryRow(ctx, `
			SELECT p.name FROM products p JOIN stock_count_lines l ON l.product_id = p.id
			WHERE l.count_id = $2 AND p.workspace_id = $1 AND `+neverCounted("$1")+` ORDER BY lower(p.name) LIMIT 1`, workspaceID, id).Scan(&name)
		if err == nil {
			return &ErrCountUnknown{Product: name}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check counted: %w", err)
		}
	}
	var changes []stockChange
	var unsure []domain.StockCountLine
	applied, expected := make([]int32, len(lines)), make([]int32, len(lines))
	for i, l := range lines {
		expected[i] = int32(l.Expected)
		// A product switched to made to order after it was counted has no
		// stock to correct: its line is kept and changes nothing (#1158).
		if l.MadeToOrder {
			continue
		}
		if l.CountedSince {
			return &ErrCountStale{Product: l.Name}
		}
		change := l.Variance()
		// An adjustment is always the difference, whatever happened since.
		if l.Changed() && !adjust {
			choice := d.Each[l.ProductID]
			if d.Seen != nil {
				if l.NearMoves > 0 {
					choice = cmp.Or(choice, d.Near)
				} else {
					choice = cmp.Or(choice, d.All)
				}
				if d.Seen[l.ProductID] != l.LastMove {
					choice = ""
				}
			}
			switch choice {
			case domain.CountKeepChanges:
			case domain.CountExact:
				change = l.Counted - l.Current
			case domain.CountLeave:
				unsure = append(unsure, l)
				continue
			case domain.CountAfterNear:
				l.Expected += l.NearMoved
				change = l.Variance()
			default:
				return ErrCountNeedsDecision
			}
		}
		applied[i], expected[i] = int32(change), int32(l.Expected)
		if change != 0 {
			note := fmt.Sprintf("Stock count #%d: counted %d, expected %d", id, l.Counted, l.Expected)
			if adjust {
				note = fmt.Sprintf("Stock adjustment #%d", id)
			}
			changes = append(changes, stockChange{ProductID: l.ProductID, Change: change, Note: note})
		}
	}
	movements, err := moveStockMany(ctx, tx, workspaceID, changes, reason, by)
	if err != nil {
		return err
	}
	ids, moved := make([]int64, len(lines)), make([]int64, len(lines))
	for i, l := range lines {
		ids[i], moved[i] = int64(l.ProductID), movements[l.ProductID]
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stock_count_lines l SET applied_change = c.change, movement_id = NULLIF(c.movement, 0), expected = c.expected
		FROM unnest($2::bigint[], $3::int[], $4::bigint[], $5::int[]) AS c(id, change, movement, expected)
		WHERE l.count_id = $1 AND l.product_id = c.id`, id, ids, applied, moved, expected); err != nil {
		return fmt.Errorf("record applied count: %w", err)
	}
	if len(unsure) > 0 {
		why := func(l domain.StockCountLine) string {
			return fmt.Sprintf("Its stock changed about when it was counted, so it was left at %d. Count it again to be sure.", l.Current)
		}
		if err := leaveOut(ctx, tx, id, unsure, why); err != nil {
			return err
		}
	}
	if adjust { // keep the stock it was really added to
		if _, err := tx.Exec(ctx, `
			UPDATE stock_count_lines l SET counted = p.stock_quantity, expected = p.stock_quantity - l.applied_change
			FROM products p WHERE l.count_id = $1 AND p.id = l.product_id`, id); err != nil {
			return fmt.Errorf("record adjusted stock: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stock_counts SET status = 'posted', posted_by = $2, posted_email = $3, posted_at = NOW() WHERE id = $1`,
		id, nullIfZero(by.ID), by.Email); err != nil {
		return fmt.Errorf("post stock count: %w", err)
	}
	return tx.Commit(ctx)
}

// lockCounted locks a count's products, in ID order.
func lockCounted(ctx context.Context, tx pgx.Tx, id int) error {
	if _, err := tx.Exec(ctx, `
		SELECT p.id FROM products p JOIN stock_count_lines l ON l.product_id = p.id
		WHERE l.count_id = $1 ORDER BY p.id FOR UPDATE OF p`, id); err != nil {
		return fmt.Errorf("lock products: %w", err)
	}
	return nil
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
	Kind       string
	JoinedInto int // the count its areas were added to, or 0
}

// RecentStockCounts lists workspaceID's latest counts, open drafts first so
// that counts posted since never push unfinished work off the list.
func RecentStockCounts(ctx context.Context, db StockCountDB, workspaceID, limit int) ([]StockCountSummary, error) {
	rows, err := db.Query(ctx, `
		SELECT c.id, c.status, c.created_at, c.created_email, COUNT(l.product_id)::int,
		       COALESCE(SUM(l.counted - l.expected), 0)::bigint, c.kind, COALESCE(c.joined_into, 0)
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
		if err := rows.Scan(&s.ID, &s.Status, &s.CreatedAt, &s.By, &s.Products, &s.Difference, &s.Kind, &s.JoinedInto); err != nil {
			return nil, fmt.Errorf("scan stock count: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ClosedCountTokens returns the form tokens of workspaceID's latest posted
// or discarded counts, so a device can drop the numbers it kept for them. So
// is a draft with a named area: its numbers are saved, and kept on the phone
// they would be counted again in the next area (#458).
func ClosedCountTokens(ctx context.Context, db StockCountDB, workspaceID, limit int) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT c.client_token FROM stock_counts c
		WHERE c.workspace_id = $1 AND c.client_token <> ''
		  AND (c.status <> 'draft' OR EXISTS (SELECT 1 FROM stock_count_areas a WHERE a.count_id = c.id))
		ORDER BY c.id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("closed count tokens: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
