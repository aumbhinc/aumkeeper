package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/advice"
	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// AdviceRepository reads the records behind the owner's recommendations and
// brief (#1467). It only reads: every query runs in one read-only snapshot,
// and every one is limited to the workspace.
type AdviceRepository struct {
	pool *pgxpool.Pool
}

func NewAdviceRepository(pool *pgxpool.Pool) *AdviceRepository { return &AdviceRepository{pool: pool} }

// ErrAdviceOwner refuses anyone who is not an owner of the workspace.
var ErrAdviceOwner = errors.New("advice: owner access required")

// snapshot runs f in one read-only snapshot after checking, in it, that
// userID owns ws. It gives f the business's time zone and currency.
func (r *AdviceRepository) snapshot(ctx context.Context, ws, userID int, f func(tx pgx.Tx, loc *time.Location, cur currency.Currency) error) error {
	return r.snapshotFor(ctx, ws, userID, []string{domain.RoleOwner}, f)
}

// snapshotFor is snapshot for anyone with one of the roles.
func (r *AdviceRepository) snapshotFor(ctx context.Context, ws, userID int, roles []string, f func(tx pgx.Tx, loc *time.Location, cur currency.Currency) error) error {
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var zone, code string
		err := tx.QueryRow(ctx, `
			SELECT w.time_zone, w.currency FROM workspaces w
			JOIN workspace_members m ON m.workspace_id = w.id AND m.user_id = $2 AND m.role = ANY($3)
			WHERE w.id = $1`, ws, userID, roles).Scan(&zone, &code)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAdviceOwner
		}
		if err != nil {
			return fmt.Errorf("advice business: %w", err)
		}
		loc := config.BusinessLocation(config.WithBusinessLocation(ctx, zone), config.Location())
		return f(tx, loc, currency.For(code))
	})
}

// saleLines are fulfilled sale lines and their returns as dated events, in
// single stock units, for $1 the workspace and $2..$3 the dates. A
// whole-order discount is shared across lines the way refunds share it
// (see topProductsSQL). cost_cents is NULL when no cost was captured. sold
// marks a real sale: a voided one never happened, so it is neither a sale
// nor a return, though both sides stay in the sums.
const saleLines = `
	WITH scope AS (
		SELECT o.id, o.order_date, o.created_at, (o.total - o.tax) * 100 AS net, o.subtotal,
		       EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void') AS voided
		FROM orders o WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
		  AND (o.order_date BETWEEN $2::date AND $3::date OR EXISTS (
		    SELECT 1 FROM sale_reversals r WHERE r.order_id = o.id AND r.reversal_date BETWEEN $2::date AND $3::date))
	), line AS (
		SELECT i.id, o.id AS order_id, i.product_id, i.quantity, i.pack_units, i.unit_cost_snapshot, o.order_date, o.created_at, o.voided,
		       COALESCE(FLOOR(o.net * SUM(i.line_total) OVER (PARTITION BY o.id ORDER BY i.id) / NULLIF(o.subtotal, 0))
		              - FLOOR(o.net * (SUM(i.line_total) OVER (PARTITION BY o.id ORDER BY i.id) - i.line_total)
		                               / NULLIF(o.subtotal, 0)), 0) AS net_cents
		FROM scope o JOIN order_items i ON i.order_id = o.id
	), back AS (
		SELECT l.*, ri.restocked, r.reversal_date, r.created_at AS returned_at, ri.quantity AS qty, ri.cost_cents AS back_cost,
		       SUM(ri.quantity) OVER (PARTITION BY l.id ORDER BY r.id) AS returned
		FROM line l JOIN sale_reversal_items ri ON ri.item_id = l.id
		JOIN sale_reversals r ON r.id = ri.reversal_id
	), shelved AS (
		SELECT id, SUM(qty) AS qty FROM back WHERE restocked GROUP BY id
	), ev AS (
		SELECT order_id, product_id, order_date AS d, order_date AS sold_on, created_at AS at, quantity::bigint * pack_units AS units, 0::bigint AS back_units, NOT voided AS sold,
		       net_cents, unit_cost_snapshot * quantity * pack_units * 100 AS cost_cents,
		       CASE WHEN voided THEN 0 ELSE (quantity - COALESCE(shelved.qty, 0))::bigint * pack_units END AS kept_units,
		       CASE WHEN voided THEN 0 ELSE net_cents - FLOOR(net_cents * COALESCE(shelved.qty, 0) / quantity) END AS kept_net,
		       CASE WHEN voided THEN 0 ELSE unit_cost_snapshot * (quantity - COALESCE(shelved.qty, 0)) * pack_units * 100 END AS kept_cost
		FROM line LEFT JOIN shelved USING (id) WHERE order_date BETWEEN $2::date AND $3::date
		UNION ALL
		SELECT order_id, product_id, reversal_date, order_date, returned_at, -(qty::bigint * pack_units), CASE WHEN voided THEN 0 ELSE qty::bigint * pack_units END, false,
		       FLOOR(net_cents * (returned - qty) / quantity) - FLOOR(net_cents * returned / quantity),
		       -back_cost, 0, 0, 0
		FROM back WHERE reversal_date BETWEEN $2::date AND $3::date
	)`

func isoDay(t time.Time) string { return t.Format(time.DateOnly) }

// Facts reads everything the recommendations need as of now.
func (r *AdviceRepository) Facts(ctx context.Context, ws, userID int, now time.Time) (*advice.Facts, error) {
	var f *advice.Facts
	err := r.snapshot(ctx, ws, userID, func(tx pgx.Tx, loc *time.Location, cur currency.Currency) error {
		today := config.BusinessDate(now, loc)
		f = &advice.Facts{Today: today, From: today.AddDate(0, 0, -advice.WindowDays), To: today.AddDate(0, 0, -1), Money: cur.Cents, Scale: advice.Scale(cur.Code)}
		q := adviceQuery{tx: tx, ws: ws, loc: loc, f: f, now: now,
			start: config.BusinessDayStart(f.From, loc), end: config.BusinessDayStart(today, loc)}
		for _, step := range []func(context.Context) error{
			q.products, q.counts, q.purchases, q.periods, q.hours, q.debtors, q.lateOrders, q.forecast,
		} {
			if err := step(ctx); err != nil {
				return err
			}
		}
		var err error
		f.NotCounted, err = NotCountedProducts(ctx, tx, ws)
		return err
	})
	if err != nil {
		return nil, err
	}
	// Waste and the books have their own readers, with their own rules.
	start, end := f.From, f.Today
	loc, err := r.location(ctx, ws)
	if err != nil {
		return nil, err
	}
	waste, err := NewReportRepository(New(r.pool)).Waste(ctx, ws, config.BusinessDayStart(start, loc), config.BusinessDayStart(end, loc))
	if err != nil {
		return nil, err
	}
	for _, l := range waste.Lines {
		f.Waste = append(f.Waste, advice.Waste{ProductID: l.ProductID, Name: l.Name, Units: int64(l.Units),
			CostCents: l.CostCents, CostKnown: l.CostKnown})
	}
	if f.Books, err = r.books(ctx, ws, userID, f.Today); err != nil {
		return nil, err
	}
	return f, nil
}

// Buying is what the buying plan reads: products, their sales and what each
// supplier last charged. Owners and admins, who can order; ErrNotManager for
// others.
func (r *AdviceRepository) Buying(ctx context.Context, ws, userID int, now time.Time) (*advice.Facts, error) {
	var f *advice.Facts
	err := r.snapshotFor(ctx, ws, userID, []string{domain.RoleOwner, domain.RoleAdmin}, func(tx pgx.Tx, loc *time.Location, cur currency.Currency) error {
		today := config.BusinessDate(now, loc)
		f = &advice.Facts{Today: today, From: today.AddDate(0, 0, -advice.WindowDays), To: today.AddDate(0, 0, -1), Money: cur.Cents, Scale: advice.Scale(cur.Code)}
		q := adviceQuery{tx: tx, ws: ws, loc: loc, f: f, now: now,
			start: config.BusinessDayStart(f.From, loc), end: config.BusinessDayStart(today, loc)}
		if err := q.products(ctx); err != nil {
			return err
		}
		f.Cut = len(f.Products) == maxAdviceProducts
		if err := q.lastPrices(ctx, today.AddDate(0, 0, -advice.PriceDays)); err != nil {
			return err
		}
		var err error
		f.NotCounted, err = NotCountedProducts(ctx, tx, ws)
		return err
	})
	if errors.Is(err, ErrAdviceOwner) {
		return nil, ErrNotManager
	}
	return f, err
}

func (r *AdviceRepository) location(ctx context.Context, ws int) (*time.Location, error) {
	var zone string
	if err := r.pool.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE id = $1`, ws).Scan(&zone); err != nil {
		return nil, fmt.Errorf("advice time zone: %w", err)
	}
	return config.BusinessLocation(config.WithBusinessLocation(ctx, zone), config.Location()), nil
}

// maxAdviceProducts bounds what one page reads: the products that matter
// most, by recent sales and then by the money in their stock.
const maxAdviceProducts = 5000

// adviceQuery is one snapshot's reads. start and end are the instants the
// recent period begins and ends.
type adviceQuery struct {
	tx         pgx.Tx
	ws         int
	loc        *time.Location
	f          *advice.Facts
	start, end time.Time
	now        time.Time
}

// each runs sql and calls scan for every row.
func (q adviceQuery) each(ctx context.Context, what, sql string, scan func(pgx.Rows) error, args ...any) error {
	rows, err := q.tx.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("advice %s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("advice %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("advice %s: %w", what, err)
	}
	return nil
}

func (q adviceQuery) products(ctx context.Context) error {
	return q.each(ctx, "products", saleLines+`, sums AS (
		SELECT product_id,
		       COALESCE(SUM(units) FILTER (WHERE d >= $4::date), 0)::bigint AS u1,
		       COALESCE(SUM(back_units) FILTER (WHERE d >= $4::date), 0)::bigint AS b1,
		       COALESCE(SUM(net_cents) FILTER (WHERE d >= $4::date), 0)::bigint AS n1,
		       COALESCE(ROUND(SUM(cost_cents) FILTER (WHERE d >= $4::date)), 0)::bigint AS c1,
		       COUNT(*) FILTER (WHERE d >= $4::date AND cost_cents IS NULL) = 0 AS k1,
		       COALESCE(SUM(units) FILTER (WHERE d >= $4::date AND sold), 0)::bigint AS su1,
		       COALESCE(SUM(back_units) FILTER (WHERE d >= $4::date AND sold_on >= $4::date), 0)::bigint AS ob1,
		       COALESCE(SUM(kept_units) FILTER (WHERE d >= $4::date), 0)::bigint AS ku1,
		       COALESCE(SUM(kept_net) FILTER (WHERE d >= $4::date), 0)::bigint AS sn1,
		       COALESCE(ROUND(SUM(kept_cost) FILTER (WHERE d >= $4::date)), 0)::bigint AS sc1,
		       COALESCE(SUM(units) FILTER (WHERE d < $4::date), 0)::bigint AS u0,
		       COALESCE(SUM(back_units) FILTER (WHERE d < $4::date), 0)::bigint AS b0,
		       COALESCE(SUM(net_cents) FILTER (WHERE d < $4::date), 0)::bigint AS n0,
		       COALESCE(ROUND(SUM(cost_cents) FILTER (WHERE d < $4::date)), 0)::bigint AS c0,
		       COUNT(*) FILTER (WHERE d < $4::date AND cost_cents IS NULL) = 0 AS k0,
		       COALESCE(SUM(units) FILTER (WHERE d < $4::date AND sold), 0)::bigint AS su0,
		       COALESCE(SUM(kept_units) FILTER (WHERE d < $4::date), 0)::bigint AS ku0,
		       COALESCE(SUM(kept_net) FILTER (WHERE d < $4::date), 0)::bigint AS sn0,
		       COALESCE(ROUND(SUM(kept_cost) FILTER (WHERE d < $4::date)), 0)::bigint AS sc0
		FROM ev GROUP BY product_id
	), coming AS (
		SELECT l.product_id,
		       SUM(`+poStockOutstandingSQL+`) FILTER (WHERE o.status IN ('sent', 'partly_received')) AS ordered,
		       SUM(`+poStockOutstandingSQL+`) FILTER (WHERE o.status IN ('draft', 'approved')) AS draft
		FROM purchase_order_lines l JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
		WHERE l.workspace_id = $1 AND o.status IN ('draft', 'approved', 'sent', 'partly_received')
		GROUP BY l.product_id
	), lead AS (
		SELECT DISTINCT ON (l.product_id) l.product_id, s.lead_time_days
		FROM purchase_order_lines l
		JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id AND o.status <> 'cancelled'
		JOIN suppliers s ON s.workspace_id = o.workspace_id AND s.id = o.supplier_id
		WHERE l.workspace_id = $1 ORDER BY l.product_id, o.id DESC
	), sold AS (
		-- An open order counts: somebody wants it, and it has left the stock.
		SELECT i.product_id, MAX(o.order_date) AS on_day,
		       COALESCE(SUM(i.quantity::bigint * i.pack_units) FILTER (WHERE o.status = 'open' AND o.order_date BETWEEN $4::date AND $3::date), 0)::bigint AS open_units
		FROM orders o JOIN order_items i ON i.order_id = o.id
		WHERE o.workspace_id = $1 AND o.status IN ('fulfilled', 'open')
		  AND NOT EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void') GROUP BY i.product_id
	), arrived AS (
		SELECT product_id, MAX(created_at) AS at FROM stock_movements
		WHERE workspace_id = $1 AND reason = 'received' GROUP BY product_id
	)
	SELECT p.id, p.name, (p.price * 100)::bigint, (p.cost * 100)::bigint, p.stock_quantity, p.reorder_level,
	       p.created_at, COALESCE(s.u1, 0), COALESCE(s.b1, 0), COALESCE(s.n1, 0), COALESCE(s.c1, 0), COALESCE(s.k1, true), COALESCE(s.su1, 0), COALESCE(s.ob1, 0), COALESCE(s.ku1, 0), COALESCE(s.sn1, 0), COALESCE(s.sc1, 0),
	       COALESCE(s.u0, 0), COALESCE(s.b0, 0), COALESCE(s.n0, 0), COALESCE(s.c0, 0), COALESCE(s.k0, true), COALESCE(s.su0, 0), COALESCE(s.ku0, 0), COALESCE(s.sn0, 0), COALESCE(s.sc0, 0),
	       COALESCE(c.ordered, 0)::bigint, COALESCE(c.draft, 0)::bigint, COALESCE(l.lead_time_days, 0),
	       sold.on_day, COALESCE(sold.open_units, 0), a.at,
	       -- Goods: it was bought at a recorded cost, or the business sells
	       -- goods and it was delivered or its number is one a shelf could hold.
	       NOT p.online_inquiry AND (
	         EXISTS (SELECT 1 FROM stock_receipts b WHERE b.workspace_id = p.workspace_id AND b.product_id = p.id AND b.unit_cost > 0) OR
	         (w.industry IN ('', 'Retail', 'Wholesale & distribution') AND (a.at IS NOT NULL OR p.stock_quantity < 1000))),
	       `+neverCounted("$1")+`
	FROM products p
	JOIN workspaces w ON w.id = p.workspace_id
	LEFT JOIN sums s ON s.product_id = p.id
	LEFT JOIN coming c ON c.product_id = p.id
	LEFT JOIN lead l ON l.product_id = p.id
	LEFT JOIN sold ON sold.product_id = p.id
	LEFT JOIN arrived a ON a.product_id = p.id
	WHERE p.workspace_id = $1 AND p.status = 'active'
	ORDER BY COALESCE(s.n1, 0) DESC, p.stock_quantity * p.cost DESC, p.id LIMIT $5`,
		func(rows pgx.Rows) error {
			var p advice.Product
			var added time.Time
			var sold, arrived *time.Time
			a, b := &p.Recent, &p.Prior
			if err := rows.Scan(&p.ID, &p.Name, &p.PriceCents, &p.CostCents, &p.Stock, &p.ReorderLevel, &added,
				&a.Units, &a.ReturnedUnits, &a.NetCents, &a.CostCents, &a.CostKnown, &a.SoldUnits, &a.OwnReturnedUnits, &a.KeptUnits, &a.KeptNetCents, &a.KeptCostCents,
				&b.Units, &b.ReturnedUnits, &b.NetCents, &b.CostCents, &b.CostKnown, &b.SoldUnits, &b.KeptUnits, &b.KeptNetCents, &b.KeptCostCents,
				&p.OnOrder, &p.Unsent, &p.LeadDays, &sold, &a.OpenUnits, &arrived, &p.Goods, &p.NotCounted); err != nil {
				return err
			}
			p.DaysOnFile = max(int(q.f.Today.Sub(config.BusinessDate(added, q.loc)).Hours()/24), 0)
			if sold != nil {
				p.LastSold = *sold
			}
			if arrived != nil {
				p.LastReceived, p.ArrivedAt = config.BusinessDate(*arrived, q.loc), *arrived
			}
			q.f.Products = append(q.f.Products, p)
			return nil
		},
		q.ws, isoDay(q.f.From.AddDate(0, 0, -advice.WindowDays)), isoDay(q.f.To), isoDay(q.f.From),
		maxAdviceProducts)
}

// countsBack is how far before the period counts are read, to recognize one
// inside it that only takes back a wrong count.
const countsBack = 8 * 7 * 24 * time.Hour

// counts works out what shelf counts found missing in the period.
func (q adviceQuery) counts(ctx context.Context) error {
	moves := map[int][]advice.CountMove{}
	if err := q.each(ctx, "counts", `
		SELECT product_id, change, reason = 'counted', created_at FROM stock_movements
		WHERE workspace_id = $1 AND reason IN ('counted', 'correction') AND created_at >= $2 AND created_at < $3
		ORDER BY product_id, created_at, id`,
		func(rows pgx.Rows) error {
			var id int
			var m advice.CountMove
			if err := rows.Scan(&id, &m.Change, &m.Counted, &m.At); err != nil {
				return err
			}
			moves[id] = append(moves[id], m)
			return nil
		}, q.ws, q.start.Add(-countsBack), q.now); err != nil {
		return err
	}
	for i := range q.f.Products {
		p := &q.f.Products[i]
		p.CountedShort, p.CountedMore, p.CountedShortEvents = advice.CountedShort(moves[p.ID], q.start, q.end)
	}
	return nil
}

// purchases reads each product's ten newest deliveries that had a cost.
func (q adviceQuery) purchases(ctx context.Context) error {
	at := make(map[int]*advice.Product, len(q.f.Products))
	for i := range q.f.Products {
		at[q.f.Products[i].ID] = &q.f.Products[i]
	}
	return q.each(ctx, "deliveries", `
		SELECT product_id, supplier_id, supplier, cents, created_at FROM (
			SELECT r.product_id, COALESCE(s.id, 0) AS supplier_id, COALESCE(s.name, '') AS supplier,
			       (r.unit_cost * 100)::float8 AS cents, r.created_at, r.id,
			       ROW_NUMBER() OVER (PARTITION BY r.product_id ORDER BY r.created_at DESC, r.id DESC) AS n
			FROM stock_receipts r
			LEFT JOIN purchase_order_lines l ON l.workspace_id = r.workspace_id AND l.id = r.po_line_id
			LEFT JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
			LEFT JOIN suppliers s ON s.workspace_id = o.workspace_id AND s.id = o.supplier_id
			WHERE r.workspace_id = $1 AND r.unit_cost > 0
		) d WHERE n <= 10 ORDER BY product_id, n`,
		func(rows pgx.Rows) error {
			var id int
			var b advice.Purchase
			var on time.Time
			if err := rows.Scan(&id, &b.SupplierID, &b.Supplier, &b.UnitCents, &on); err != nil {
				return err
			}
			b.On = config.BusinessDate(on, q.loc)
			if p := at[id]; p != nil {
				p.Purchases = append(p.Purchases, b)
			}
			return nil
		}, q.ws)
}

// lastPrices reads each supplier's newest delivery of each product that had a
// cost, since a day, newest first.
func (q adviceQuery) lastPrices(ctx context.Context, since time.Time) error {
	at := make(map[int]*advice.Product, len(q.f.Products))
	for i := range q.f.Products {
		at[q.f.Products[i].ID] = &q.f.Products[i]
	}
	return q.each(ctx, "supplier prices", `
		SELECT product_id, supplier_id, supplier, cents, pack_units, pack_cents, created_at FROM (
			SELECT DISTINCT ON (r.product_id, COALESCE(s.id, 0)) r.product_id, COALESCE(s.id, 0) AS supplier_id, COALESCE(s.name, '') AS supplier,
			       (r.unit_cost * 100)::float8 AS cents, r.pack_units,
			       round(COALESCE(r.pack_cost, r.unit_cost * r.pack_units) * 100)::bigint AS pack_cents, r.created_at, r.id
			FROM stock_receipts r
			LEFT JOIN purchase_order_lines l ON l.workspace_id = r.workspace_id AND l.id = r.po_line_id
			LEFT JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
			LEFT JOIN suppliers s ON s.workspace_id = o.workspace_id AND s.id = o.supplier_id
			WHERE r.workspace_id = $1 AND r.unit_cost > 0 AND r.created_at >= $2
			ORDER BY r.product_id, COALESCE(s.id, 0), r.created_at DESC, r.id DESC
		) d ORDER BY product_id, created_at DESC, id DESC`,
		func(rows pgx.Rows) error {
			var id int
			var b advice.Purchase
			var on time.Time
			if err := rows.Scan(&id, &b.SupplierID, &b.Supplier, &b.UnitCents, &b.PackUnits, &b.PackCents, &on); err != nil {
				return err
			}
			b.On = config.BusinessDate(on, q.loc)
			if p := at[id]; p != nil {
				p.Purchases = append(p.Purchases, b)
			}
			return nil
		}, q.ws, config.BusinessDayStart(since, q.loc))
}

func (q adviceQuery) periods(ctx context.Context) error {
	var err error
	var t advice.Totals
	if t, err = q.totals(ctx, q.f.From, q.f.To, nil, false); err != nil {
		return err
	}
	q.f.Recent = t.Period
	if t, err = q.totals(ctx, q.f.From.AddDate(0, 0, -advice.WindowDays), q.f.From.AddDate(0, 0, -1), nil, false); err != nil {
		return err
	}
	q.f.Prior = t.Period
	return nil
}

// totals reads one inclusive range of dates. With until, sales and refunds
// entered later in the day than that are left out, so that a day still
// running can be set against the same hours of an earlier one. With open,
// orders not handed over yet are counted too, as the brief needs: an earlier
// period's have been handed over since. A voided sale never happened. An
// entry dated to another day than it was typed counts for its whole date.
func (q adviceQuery) totals(ctx context.Context, from, to time.Time, until *time.Time, open bool) (advice.Totals, error) {
	var t advice.Totals
	var cut *string
	if until != nil {
		s := until.In(q.loc).Format("15:04:05.999999")
		cut = &s
	}
	var missing int64
	err := q.tx.QueryRow(ctx, `
		WITH sale AS (
			SELECT o.id, o.order_date, (o.total - o.tax) * 100 AS net, o.discount, o.subtotal, o.status
			FROM orders o WHERE o.workspace_id = $1 AND (o.status = 'fulfilled' OR ($6::boolean AND o.status = 'open')) AND o.order_date BETWEEN $2::date AND $3::date
			  AND NOT EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void')
			  AND ($4::time IS NULL OR (o.created_at AT TIME ZONE $5)::date <> o.order_date OR (o.created_at AT TIME ZONE $5)::time <= $4::time)
		), item AS (
			SELECT s.id, COALESCE(SUM(i.unit_cost_snapshot * i.quantity * i.pack_units), 0) * 100 AS cost,
			       COALESCE(SUM(i.discount), 0) AS off,
			       COUNT(i.id) = 0 OR COUNT(i.unit_cost_snapshot) <> COUNT(i.id) AS incomplete
			FROM sale s LEFT JOIN order_items i ON i.order_id = s.id GROUP BY s.id
		), back AS (
			SELECT r.id, r.net_cents, COALESCE(SUM(ri.cost_cents), 0) AS cost, COALESCE(BOOL_OR(ri.cost_cents IS NULL), false) AS incomplete
			FROM sale_reversals r JOIN orders o ON o.id = r.order_id
			LEFT JOIN sale_reversal_items ri ON ri.reversal_id = r.id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND r.kind <> 'void' AND r.reversal_date BETWEEN $2::date AND $3::date
			  AND ($4::time IS NULL OR (r.created_at AT TIME ZONE $5)::date <> r.reversal_date OR (r.created_at AT TIME ZONE $5)::time <= $4::time)
			GROUP BY r.id
		)
		SELECT (COALESCE((SELECT SUM(net) FROM sale), 0) - COALESCE((SELECT SUM(net_cents) FROM back), 0))::bigint,
		       ROUND(COALESCE((SELECT SUM(cost) FROM item), 0) - COALESCE((SELECT SUM(cost) FROM back), 0))::bigint,
		       (SELECT COUNT(*) FROM item WHERE incomplete) + (SELECT COUNT(*) FROM back WHERE incomplete),
		       (SELECT COUNT(*) FROM sale),
		       ((COALESCE((SELECT SUM(discount) FROM sale), 0) + COALESCE((SELECT SUM(off) FROM item), 0)) * 100)::bigint,
		       ((COALESCE((SELECT SUM(subtotal) FROM sale), 0) + COALESCE((SELECT SUM(off) FROM item), 0)) * 100)::bigint,
		       (SELECT COUNT(DISTINCT order_date) FROM sale)::int,
		       COALESCE((SELECT SUM(net_cents) FROM back), 0)::bigint,
		       COALESCE((SELECT SUM(cents) FROM financial_tender_events
		                 WHERE workspace_id = $1 AND business_date BETWEEN $2::date AND $3::date), 0)::bigint,
		       EXISTS (SELECT 1 FROM orders WHERE workspace_id = $1 AND status = 'fulfilled' AND order_date BETWEEN $2::date AND $3::date),
		       COALESCE((SELECT SUM(net) FROM sale WHERE status = 'open'), 0)::bigint,
		       EXISTS (SELECT 1 FROM orders WHERE workspace_id = $1 AND status = 'fulfilled' AND order_date <= $2::date)`,
		q.ws, isoDay(from), isoDay(to), cut, q.loc.String(), open).Scan(
		&t.NetCents, &t.CostCents, &missing, &t.Orders, &t.DiscountCents, &t.ListCents, &t.DaysWithSales, &t.RefundCents, &t.CollectedCents, &t.Traded, &t.OpenCents, &t.Whole)
	if err != nil {
		return t, fmt.Errorf("advice totals: %w", err)
	}
	t.CostKnown = missing == 0
	start, end := config.BusinessDayStart(from, q.loc), config.BusinessDayStart(to.AddDate(0, 0, 1), q.loc)
	if until != nil {
		l := until.In(q.loc)
		end = *until
		if day := config.BusinessDate(*until, q.loc); !day.Equal(to) {
			end = time.Date(to.Year(), to.Month(), to.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), q.loc)
		}
	}
	if err := q.tx.QueryRow(ctx, `
		SELECT COALESCE(ROUND(SUM(EXTRACT(EPOCH FROM LEAST(COALESCE(t.clock_out, NOW()), $3) - GREATEST(t.clock_in, $2)))
		         FILTER (WHERE COALESCE(t.clock_out, NOW()) - t.clock_in <= interval '16 hours') / 60), 0)::bigint,
		       COUNT(*) FILTER (WHERE COALESCE(t.clock_out, NOW()) - t.clock_in > interval '16 hours')::int
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, NOW()) > $2`,
		q.ws, start, end).Scan(&t.StaffMinutes, &t.LongShifts); err != nil {
		return t, fmt.Errorf("advice staff time: %w", err)
	}
	return t, nil
}

// hours reads counter sales by the hour they were rung up, less what was
// refunded from them later, and the staff time in each hour. Only sales
// dated the day they were typed are used.
func (q adviceQuery) hours(ctx context.Context) error {
	var hs [24]advice.Hour
	days := [24]map[string]bool{}
	for i := range hs {
		hs[i] = advice.Hour{Hour: i, CostKnown: true}
		days[i] = map[string]bool{}
	}
	if err := q.each(ctx, "hours", `
		SELECT EXTRACT(HOUR FROM o.created_at AT TIME ZONE $4)::int, o.order_date::text,
		       ((o.total - o.tax) * 100)::bigint - COALESCE(b.net, 0)::bigint,
		       ROUND(COALESCE(i.cost, 0) - COALESCE(b.cost, 0))::bigint,
		       COALESCE(i.complete, false) AND NOT COALESCE(b.incomplete, false)
		FROM orders o
		LEFT JOIN LATERAL (
			SELECT SUM(unit_cost_snapshot * quantity * pack_units) * 100 AS cost, COUNT(unit_cost_snapshot) = COUNT(*) AS complete
			FROM order_items WHERE order_id = o.id HAVING COUNT(*) > 0
		) i ON true
		LEFT JOIN LATERAL (
			SELECT SUM(r.net_cents) AS net,
			       (SELECT SUM(x.cost_cents) FROM sale_reversal_items x JOIN sale_reversals y ON y.id = x.reversal_id WHERE y.order_id = o.id) AS cost,
			       EXISTS (SELECT 1 FROM sale_reversal_items x JOIN sale_reversals y ON y.id = x.reversal_id WHERE y.order_id = o.id AND x.cost_cents IS NULL) AS incomplete
			FROM sale_reversals r WHERE r.order_id = o.id
		) b ON true
		WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.channel = 'counter'
		  AND o.order_date BETWEEN $2::date AND $3::date AND (o.created_at AT TIME ZONE $4)::date = o.order_date
		  AND NOT EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void')`,
		func(rows pgx.Rows) error {
			var h int
			var day string
			var net, cost int64
			var known bool
			if err := rows.Scan(&h, &day, &net, &cost, &known); err != nil {
				return err
			}
			hs[h].Orders++
			hs[h].NetCents += net
			hs[h].CostCents += cost
			hs[h].CostKnown = hs[h].CostKnown && known
			days[h][day] = true
			return nil
		}, q.ws, isoDay(q.f.From), isoDay(q.f.To), q.loc.String()); err != nil {
		return err
	}
	var seconds [24]float64
	if err := q.each(ctx, "staff hours", `
		SELECT GREATEST(t.clock_in, $2), LEAST(COALESCE(t.clock_out, NOW()), $3)
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, NOW()) > $2
		  AND COALESCE(t.clock_out, NOW()) - t.clock_in <= interval '16 hours'`,
		func(rows pgx.Rows) error {
			var in, out time.Time
			if err := rows.Scan(&in, &out); err != nil {
				return err
			}
			for at := in; at.Before(out); {
				l := at.In(q.loc)
				next := at.Add(time.Hour - time.Duration(l.Minute())*time.Minute - time.Duration(l.Second())*time.Second - time.Duration(l.Nanosecond()))
				if next.After(out) {
					next = out
				}
				seconds[l.Hour()] += next.Sub(at).Seconds()
				days[l.Hour()][l.Format(time.DateOnly)] = true
				at = next
			}
			return nil
		}, q.ws, q.start, q.end); err != nil {
		return err
	}
	for i := range hs {
		hs[i].StaffMinutes, hs[i].Days = int64(seconds[i]/60+0.5), len(days[i])
		if hs[i].Orders > 0 || hs[i].StaffMinutes > 0 {
			q.f.Hours = append(q.f.Hours, hs[i])
		}
	}
	return nil
}

// forecast reads what each product's pace was four weeks ago, using only
// sales typed by then, and what was sold since. A return is left out on
// both sides: it says nothing about how many people wanted the product.
func (q adviceQuery) forecast(ctx context.Context) error {
	var past []advice.Past
	if err := q.each(ctx, "forecast", `
		WITH sale AS (
			SELECT i.product_id, i.quantity::bigint * i.pack_units AS units, o.order_date, o.created_at
			FROM orders o JOIN order_items i ON i.order_id = o.id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.order_date BETWEEN $2::date AND $4::date
			  AND NOT EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void')
		), sums AS (
			SELECT product_id,
			       COALESCE(SUM(units) FILTER (WHERE order_date < $3::date AND created_at < $5), 0)::bigint AS before,
			       COALESCE(SUM(units) FILTER (WHERE order_date >= $3::date), 0)::bigint AS since
			FROM sale GROUP BY product_id
		)
		SELECT s.before, p.created_at, s.since,
		       p.stock_quantity <= 0 OR EXISTS (SELECT 1 FROM stock_movements m
		         WHERE m.workspace_id = $1 AND m.product_id = p.id AND m.created_at >= $5 AND m.balance <= 0)
		FROM sums s JOIN products p ON p.id = s.product_id AND p.workspace_id = $1
		WHERE p.status = 'active' AND s.before > 0 ORDER BY p.id`,
		func(rows pgx.Rows) error {
			var p advice.Past
			var added time.Time
			if err := rows.Scan(&p.UnitsBefore, &added, &p.Since, &p.RanOut); err != nil {
				return err
			}
			p.DaysOnFile = int(q.f.From.Sub(config.BusinessDate(added, q.loc)).Hours() / 24)
			past = append(past, p)
			return nil
		}, q.ws, isoDay(q.f.From.AddDate(0, 0, -advice.WindowDays)), isoDay(q.f.From), isoDay(q.f.To), q.start); err != nil {
		return err
	}
	q.f.Forecast = advice.CheckForecasts(past)
	if err := q.tx.QueryRow(ctx, `SELECT COUNT(*) FROM staff WHERE workspace_id = $1 AND status = 'active'`, q.ws).Scan(&q.f.ActiveStaff); err != nil {
		return fmt.Errorf("advice staff: %w", err)
	}
	return nil
}

func (q adviceQuery) debtors(ctx context.Context) error {
	return q.each(ctx, "overdue invoices", `
		SELECT c.id, COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), NULLIF(c.company, ''), 'A customer'),
		       COUNT(*)::int, (SUM(i.amount - i.amount_paid) * 100)::bigint, MAX($2::date - i.due_date)::int
		FROM invoices i
		JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
		JOIN customers c ON c.id = o.customer_id AND c.workspace_id = i.workspace_id
		WHERE i.workspace_id = $1 AND i.status = 'unpaid' AND i.due_date < $2::date AND i.amount > i.amount_paid
		GROUP BY c.id ORDER BY 4 DESC, c.id LIMIT 10`,
		func(rows pgx.Rows) error {
			var d advice.Debtor
			if err := rows.Scan(&d.ID, &d.Name, &d.Invoices, &d.OverdueCents, &d.OldestDays); err != nil {
				return err
			}
			q.f.Debtors = append(q.f.Debtors, d)
			return nil
		}, q.ws, isoDay(q.f.Today))
}

func (q adviceQuery) lateOrders(ctx context.Context) error {
	return q.each(ctx, "late orders", `
		SELECT o.id, o.number, s.name, ($2::date - o.expected_on)::int,
		       SUM(`+poStockOutstandingSQL+`)::bigint,
		       SUM((l.ordered_units - l.received_units - l.cancelled_units) * l.unit_cost_cents)::bigint
		FROM purchase_orders o
		JOIN suppliers s ON s.workspace_id = o.workspace_id AND s.id = o.supplier_id
		JOIN purchase_order_lines l ON l.workspace_id = o.workspace_id AND l.po_id = o.id
		WHERE o.workspace_id = $1 AND o.status IN ('sent', 'partly_received') AND o.expected_on < $2::date
		GROUP BY o.id, s.name HAVING SUM(l.ordered_units - l.received_units - l.cancelled_units) > 0
		ORDER BY o.expected_on, o.id LIMIT 10`,
		func(rows pgx.Rows) error {
			var o advice.Order
			if err := rows.Scan(&o.ID, &o.Number, &o.Supplier, &o.DaysLate, &o.Units, &o.CostCents); err != nil {
				return err
			}
			q.f.LateOrders = append(q.f.LateOrders, o)
			return nil
		}, q.ws, isoDay(q.f.Today))
}

// incomeTaxCode is the chart's income tax account (internal/accounting).
const incomeTaxCode = "8140"

// books reads the last full month's posted expenses and the three months
// before, or nil when none are posted for it.
func (r *AdviceRepository) books(ctx context.Context, ws, userID int, today time.Time) (*advice.Books, error) {
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	var at []map[int64]accounting.TrialRow // balances at the end of each month, oldest first
	for i := -3; i <= 1; i++ {
		tb, err := accounting.TrialBalanceAsOf(ctx, r.pool, int64(ws), int64(userID), month.AddDate(0, i, -1))
		if err != nil {
			return nil, fmt.Errorf("advice books: %w", err)
		}
		m := map[int64]accounting.TrialRow{}
		for _, row := range tb.Rows {
			if row.Code == incomeTaxCode {
				continue // tax on the profit isn't a cost of making it
			}
			if row.Group == accounting.GroupOperatingExpense || row.Group == accounting.GroupOtherExpense {
				m[row.ID] = row
			}
		}
		at = append(at, m)
	}
	net := func(i int, id int64) int64 { return at[i][id].Debit - at[i][id].Credit }
	b := &advice.Books{Month: month}
	last := len(at) - 1
	for id, row := range at[last] {
		a := advice.Account{ID: int(id), Name: row.Name, Cents: net(last, id) - net(last-1, id)}
		var before int64
		var odd bool
		for i := 1; i < last; i++ {
			switch d := net(i, id) - net(i-1, id); {
			case d > 0:
				before += d
				a.Months++
			case d < 0:
				odd = true // a year-end closing or a reversal: no fair average
			}
		}
		if odd {
			a.Months = 0
		}
		if a.Months > 0 {
			a.AvgCents = before / int64(a.Months)
		}
		b.OperatingCents += a.Cents
		if a.Cents != 0 {
			b.Accounts = append(b.Accounts, a)
		}
	}
	if len(b.Accounts) == 0 {
		return nil, nil
	}
	sort.Slice(b.Accounts, func(i, j int) bool { return b.Accounts[i].ID < b.Accounts[j].ID })
	p, err := readProfit(ctx, r.pool, ws, month, month.AddDate(0, 1, -1))
	if err != nil {
		return nil, err
	}
	b.SalesCents = p.RevenueCents
	b.GrossCents, b.GrossKnown = p.GrossProfit()
	if err := r.pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT order_date) FILTER (WHERE order_date >= $2::date)::int,
		       COUNT(DISTINCT order_date) FILTER (WHERE order_date < $2::date) >= 5
		FROM orders o WHERE workspace_id = $1 AND status = 'fulfilled' AND order_date >= $2::date - 28 AND order_date < $3::date
		  AND NOT EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void')`,
		ws, isoDay(month), isoDay(month.AddDate(0, 1, 0))).Scan(&b.DaysWithSales, &b.SoldBefore); err != nil {
		return nil, fmt.Errorf("advice sales days: %w", err)
	}
	return b, nil
}

// Brief is the owner's brief for one span.
type Brief struct {
	From, To time.Time
	Changes  []advice.Change
	Tomorrow advice.Tomorrow
}

// Brief reads what happened over span as of now and what is known about
// tomorrow. A day is today so far; a week and four weeks end yesterday.
func (r *AdviceRepository) Brief(ctx context.Context, ws, userID int, now time.Time, span advice.Span) (Brief, error) {
	var b Brief
	err := r.snapshot(ctx, ws, userID, func(tx pgx.Tx, loc *time.Location, cur currency.Currency) error {
		today := config.BusinessDate(now, loc)
		q := adviceQuery{tx: tx, ws: ws, loc: loc}
		if span == advice.Day {
			b.From, b.To = today, today
			t, err := q.totals(ctx, today, today, &now, true)
			if err != nil {
				return err
			}
			var before []advice.Totals
			for w := 1; w <= 4; w++ {
				d := today.AddDate(0, 0, -7*w)
				was, err := q.totals(ctx, d, d, &now, true)
				if err != nil {
					return err
				}
				before = append(before, was)
			}
			b.Changes = advice.CompareDay(t, before, cur.Cents, advice.Scale(cur.Code))
		} else {
			n := 7
			if span == advice.Month {
				n = advice.WindowDays
			}
			b.From, b.To = today.AddDate(0, 0, -n), today.AddDate(0, 0, -1)
			t, err := q.totals(ctx, b.From, b.To, nil, true)
			if err != nil {
				return err
			}
			was, err := q.totals(ctx, b.From.AddDate(0, 0, -n), b.From.AddDate(0, 0, -1), nil, true)
			if err != nil {
				return err
			}
			b.Changes = advice.ComparePeriods(t, was, cur.Cents, advice.Scale(cur.Code))
		}
		var err error
		b.Tomorrow, err = q.tomorrow(ctx, today.AddDate(0, 0, 1))
		return err
	})
	return b, err
}

func (q adviceQuery) tomorrow(ctx context.Context, day time.Time) (advice.Tomorrow, error) {
	t := advice.Tomorrow{Date: day}
	start, end := config.BusinessDayStart(day, q.loc), config.BusinessDayStart(day.AddDate(0, 0, 1), q.loc)
	err := q.tx.QueryRow(ctx, `
		WITH usual AS (
			SELECT d::date AS d, COALESCE(SUM(e.net_cents), 0) AS net, COALESCE(SUM(e.sale_count), 0) AS n
			FROM generate_series($2::date - 28, $2::date - 7, interval '7 days') d
			LEFT JOIN financial_sales_events e ON e.workspace_id = $1 AND e.business_date = d::date GROUP BY d
		)
		SELECT (SELECT COUNT(*) FROM purchase_orders WHERE workspace_id = $1 AND status IN ('sent', 'partly_received') AND expected_on = $2::date),
		       (SELECT COUNT(*) FROM tasks WHERE workspace_id = $1 AND status IN ('todo', 'in_progress') AND due_date = $2::date),
		       (SELECT COUNT(*) FROM invoices WHERE workspace_id = $1 AND status = 'unpaid' AND due_date = $2::date),
		       (SELECT COALESCE(SUM(amount - amount_paid) * 100, 0)::bigint FROM invoices WHERE workspace_id = $1 AND status = 'unpaid' AND due_date = $2::date),
		       (SELECT COUNT(*) FROM orders o LEFT JOIN pickup_workflows w ON w.order_id = o.id
		          WHERE o.workspace_id = $1 AND o.status = 'open' AND o.channel = 'online_pickup' AND COALESCE(w.stage, 'new') IN ('new', 'accepted', 'preparing')),
		       (SELECT COUNT(*) FROM shifts WHERE workspace_id = $1 AND starts_at < $4 AND ends_at > $3),
		       EXISTS (SELECT 1 FROM shifts WHERE workspace_id = $1 AND starts_at >= $3::timestamptz - interval '28 days' AND starts_at < $3),
		       COALESCE((SELECT AVG(net) FROM usual WHERE n > 0), 0)::bigint, (SELECT COUNT(*) FROM usual WHERE n > 0)`,
		q.ws, isoDay(day), start, end).Scan(&t.Deliveries, &t.TasksDue, &t.InvoicesDue, &t.InvoicesCents, &t.PickupsOpen,
		&t.ShiftsPlanned, &t.UsesSchedule, &t.UsualCents, &t.UsualDays)
	if err != nil {
		return t, fmt.Errorf("advice tomorrow: %w", err)
	}
	return t, nil
}
