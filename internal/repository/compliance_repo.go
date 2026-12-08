package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

type ComplianceRepository interface {
	// Data gathers what the compliance checks need. today is the current
	// date; staleBefore is the order date before which open orders are
	// stale; weeks are the Mondays to check for pay runs, with tz the
	// time zone their weeks are measured in.
	Data(ctx context.Context, workspaceID int, today, staleBefore time.Time, weeks []time.Time, tz string) (domain.ComplianceData, error)
}

type complianceRepository struct {
	repos *Repositories
}

func NewComplianceRepository(r *Repositories) ComplianceRepository {
	return &complianceRepository{repos: r}
}

func (r *complianceRepository) Data(ctx context.Context, ws int, today, staleBefore time.Time, weeks []time.Time, tz string) (domain.ComplianceData, error) {
	db := r.repos.DB
	var d domain.ComplianceData

	rows, err := db.Query(ctx, `
		SELECT concat_ws(' ', first_name, NULLIF(middle_name, ''), last_name),
		       COALESCE(TRIM(ssn), '') = '',
		       COALESCE(TRIM(street_address), '') = '' OR COALESCE(TRIM(city), '') = ''
		         OR COALESCE(TRIM(state), '') = '' OR COALESCE(TRIM(zip_code), '') = '',
		       COALESCE(TRIM(phone_number), '') = '',
		       COALESCE(wage, 0) <= 0 OR COALESCE(TRIM(payment_frequency), '') = ''
		FROM staff
		WHERE workspace_id = $1 AND status = 'active'
		ORDER BY last_name, first_name, id`, ws)
	if err != nil {
		return d, fmt.Errorf("staff gaps: %w", err)
	}
	for rows.Next() {
		var name string
		var ssn, addr, phone, pay bool
		if err := rows.Scan(&name, &ssn, &addr, &phone, &pay); err != nil {
			rows.Close()
			return d, fmt.Errorf("scan staff: %w", err)
		}
		add := func(list *[]string, missing bool) {
			if missing {
				*list = append(*list, name)
			}
		}
		add(&d.MissingSSN, ssn)
		add(&d.MissingAddress, addr)
		add(&d.MissingPhone, phone)
		add(&d.MissingPay, pay)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, fmt.Errorf("staff gaps: %w", err)
	}

	if len(weeks) > 0 {
		rows, err = db.Query(ctx, `
			SELECT w::date
			FROM unnest($2::date[]) AS w
			WHERE EXISTS (
			        SELECT 1 FROM time_entries t JOIN staff s ON s.id = t.staff_id
			        WHERE s.workspace_id = $1
			          AND t.clock_in < (w + 7)::timestamp AT TIME ZONE $3
			          AND COALESCE(t.clock_out, NOW()) > w::timestamp AT TIME ZONE $3)
			  AND NOT EXISTS (
			        SELECT 1 FROM payroll_runs p
			        WHERE p.workspace_id = $1 AND p.period_start <= w AND p.period_end >= w + 6)
			ORDER BY w DESC`, ws, weeks, tz)
		if err != nil {
			return d, fmt.Errorf("unpaid weeks: %w", err)
		}
		for rows.Next() {
			var w time.Time
			if err := rows.Scan(&w); err != nil {
				rows.Close()
				return d, fmt.Errorf("scan week: %w", err)
			}
			d.UnpaidWeeks = append(d.UnpaidWeeks, w)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return d, fmt.Errorf("unpaid weeks: %w", err)
		}
	}

	strs := func(query string, args ...any) ([]string, error) {
		rows, err := db.Query(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}
	customer := `COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company)`
	if d.OverdueInvoices, err = strs(`
		SELECT 'INV-' || LPAD(i.number::text, 4, '0') || ' · ' || `+customer+`
		FROM invoices i JOIN orders o ON o.id = i.order_id JOIN customers c ON c.id = o.customer_id
		WHERE i.workspace_id = $1 AND i.status = 'unpaid' AND i.due_date < $2
		ORDER BY i.due_date, i.number`, ws, today); err != nil {
		return d, fmt.Errorf("overdue invoices: %w", err)
	}
	if d.StaleOrders, err = strs(`
		SELECT 'ORD-' || LPAD(o.number::text, 4, '0') || ' · ' || `+customer+`
		FROM orders o JOIN customers c ON c.id = o.customer_id
		WHERE o.workspace_id = $1 AND o.status = 'open' AND o.order_date < $2
		ORDER BY o.order_date, o.number`, ws, staleBefore); err != nil {
		return d, fmt.Errorf("stale orders: %w", err)
	}
	if d.LowStock, err = strs(`
		SELECT name FROM products
		WHERE workspace_id = $1 AND status = 'active' AND reorder_level > 0 AND stock_quantity <= reorder_level
		ORDER BY stock_quantity, lower(name)`, ws); err != nil {
		return d, fmt.Errorf("low stock: %w", err)
	}
	return d, nil
}
