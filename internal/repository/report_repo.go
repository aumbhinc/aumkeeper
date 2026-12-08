package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

type ReportRepository interface {
	// Executive builds the executive summary for workspaceID. from and to
	// are inclusive dates; start and end are the instants the range
	// begins and ends in the workspace's time zone (for staff hours);
	// today is the current date (for overdue invoices).
	Executive(ctx context.Context, workspaceID int, from, to, today, start, end time.Time) (domain.ExecutiveSummary, error)
}

type reportRepository struct {
	repos *Repositories
}

func NewReportRepository(r *Repositories) ReportRepository {
	return &reportRepository{repos: r}
}

func (r *reportRepository) Executive(ctx context.Context, ws int, from, to, today, start, end time.Time) (domain.ExecutiveSummary, error) {
	db := r.repos.DB
	s := domain.ExecutiveSummary{From: from, To: to}

	if err := db.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(total - tax), 0)::float8
		FROM orders
		WHERE workspace_id = $1 AND status <> 'cancelled' AND order_date BETWEEN $2 AND $3`,
		ws, from, to).Scan(&s.Orders, &s.Sales); err != nil {
		return s, fmt.Errorf("sales: %w", err)
	}

	rows, err := db.Query(ctx, `
		SELECT d::date, COALESCE(SUM(o.total - o.tax), 0)::float8
		FROM generate_series($2::date, $3::date, interval '1 day') d
		LEFT JOIN orders o ON o.workspace_id = $1 AND o.status <> 'cancelled' AND o.order_date = d::date
		GROUP BY d ORDER BY d`, ws, from, to)
	if err != nil {
		return s, fmt.Errorf("daily sales: %w", err)
	}
	for rows.Next() {
		var d domain.DailyAmount
		if err := rows.Scan(&d.Day, &d.Amount); err != nil {
			rows.Close()
			return s, fmt.Errorf("scan day: %w", err)
		}
		s.DailySales = append(s.DailySales, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, fmt.Errorf("daily sales: %w", err)
	}

	if err := db.QueryRow(ctx, `
		SELECT
		  COALESCE(SUM(amount) FILTER (WHERE status <> 'void' AND issue_date BETWEEN $2 AND $3), 0)::float8,
		  (SELECT COALESCE(SUM(p.amount), 0)::float8 FROM invoice_payments p
		     JOIN invoices pi ON pi.id = p.invoice_id
		     WHERE p.workspace_id = $1 AND pi.status <> 'void' AND p.paid_on BETWEEN $2 AND $3),
		  COALESCE(SUM(amount - amount_paid) FILTER (WHERE status = 'unpaid'), 0)::float8,
		  COALESCE(SUM(amount - amount_paid) FILTER (WHERE status = 'unpaid' AND due_date < $4), 0)::float8,
		  COUNT(*) FILTER (WHERE status = 'unpaid' AND due_date < $4)
		FROM invoices WHERE workspace_id = $1`,
		ws, from, to, today).Scan(&s.Invoiced, &s.Collected, &s.Outstanding, &s.Overdue, &s.OverdueCount); err != nil {
		return s, fmt.Errorf("invoices: %w", err)
	}

	ranked := func(query string) ([]domain.RankedAmount, error) {
		rows, err := db.Query(ctx, query, ws, from, to)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []domain.RankedAmount
		for rows.Next() {
			var a domain.RankedAmount
			if err := rows.Scan(&a.Name, &a.Quantity, &a.Amount); err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}
	if s.TopProducts, err = ranked(`
		SELECT i.name, SUM(i.quantity)::int, SUM(i.line_total)::float8
		FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.workspace_id = $1 AND o.status <> 'cancelled' AND o.order_date BETWEEN $2 AND $3
		GROUP BY i.product_id, i.name
		ORDER BY 3 DESC, 1 LIMIT 5`); err != nil {
		return s, fmt.Errorf("top products: %w", err)
	}
	if s.TopCustomers, err = ranked(`
		SELECT COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       COUNT(*)::int, SUM(o.total - o.tax)::float8
		FROM orders o JOIN customers c ON c.id = o.customer_id
		WHERE o.workspace_id = $1 AND o.status <> 'cancelled' AND o.order_date BETWEEN $2 AND $3
		GROUP BY c.id
		ORDER BY 3 DESC, 1 LIMIT 5`); err != nil {
		return s, fmt.Errorf("top customers: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT id, sku, name, unit, stock_quantity, reorder_level
		FROM products
		WHERE workspace_id = $1 AND status = 'active' AND reorder_level > 0 AND stock_quantity <= reorder_level
		ORDER BY stock_quantity, lower(name) LIMIT 10`, ws)
	if err != nil {
		return s, fmt.Errorf("low stock: %w", err)
	}
	for rows.Next() {
		var p domain.Product
		if err := rows.Scan(&p.ID, &p.SKU, &p.Name, &p.Unit, &p.StockQuantity, &p.ReorderLevel); err != nil {
			rows.Close()
			return s, fmt.Errorf("scan low stock: %w", err)
		}
		s.LowStock = append(s.LowStock, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, fmt.Errorf("low stock: %w", err)
	}

	if err := db.QueryRow(ctx, `
		SELECT COALESCE(SUM(EXTRACT(EPOCH FROM
		         LEAST(COALESCE(t.clock_out, NOW()), $3) - GREATEST(t.clock_in, $2))), 0)::float8 / 3600,
		       (SELECT COUNT(*) FROM staff WHERE workspace_id = $1 AND status = 'active')
		FROM time_entries t JOIN staff st ON st.id = t.staff_id
		WHERE st.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, NOW()) > $2`,
		ws, start, end).Scan(&s.StaffHours, &s.ActiveStaff); err != nil {
		return s, fmt.Errorf("staff hours: %w", err)
	}

	return s, nil
}
