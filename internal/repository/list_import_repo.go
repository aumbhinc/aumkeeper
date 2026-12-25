package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ListImportRepository saves many tasks or customers from one list (#1678):
// all of them or none, and nothing twice when a list is sent twice.
type ListImportRepository struct{ repos *Repositories }

func NewListImportRepository(r *Repositories) *ListImportRepository {
	return &ListImportRepository{repos: r}
}

// begin starts the save and makes a second copy of the same list wait, so
// it sees what the first one added.
func (r *ListImportRepository) begin(ctx context.Context, workspaceID int) (pgx.Tx, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('list_import:' || $1::bigint::text, 0))`, workspaceID); err != nil {
		tx.Rollback(ctx)
		return nil, fmt.Errorf("lock list import: %w", err)
	}
	return tx, nil
}

// AddTasks adds the tasks that are not on the task list already, and says
// how many. A task finished in the last day still counts as there, so a
// list sent again late doesn't bring it back.
func (r *ListImportRepository) AddTasks(ctx context.Context, workspaceID int, tasks []domain.Task) (int, error) {
	if len(tasks) == 0 {
		return 0, nil
	}
	tx, err := r.begin(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	added := 0
	for _, t := range tasks {
		tag, err := tx.Exec(ctx, `
			INSERT INTO tasks (workspace_id, staff_id, title, notes, priority, status, due_date, created_by, kind, repeat)
			SELECT $1::bigint, (SELECT id FROM staff WHERE id = $2::bigint AND workspace_id = $1::bigint), $3::text, $4, $5, $6, $7::date, $8, $9, $10
			WHERE NOT EXISTS (
				SELECT 1 FROM tasks
				WHERE workspace_id = $1::bigint AND lower(title) = lower($3::text)
				  AND staff_id IS NOT DISTINCT FROM $2::bigint AND due_date IS NOT DISTINCT FROM $7::date
				  AND (status IN ('todo', 'in_progress', 'submitted') OR created_at > NOW() - INTERVAL '1 day'))`,
			workspaceID, nullIfZero(t.StaffID), t.Title, t.Notes, t.Priority, t.Status, t.DueDate, nullIfZero(t.CreatedBy), t.Kind, t.Repeat)
		if err != nil {
			return 0, fmt.Errorf("add task list: %w", err)
		}
		added += int(tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return added, nil
}

// AddCustomers adds the customers that are not there already, and says how
// many. The rule is services.sameCustomer.
func (r *ListImportRepository) AddCustomers(ctx context.Context, workspaceID int, customers []domain.Customer) (int, error) {
	if len(customers) == 0 {
		return 0, nil
	}
	tx, err := r.begin(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	added := 0
	for _, c := range customers {
		tag, err := tx.Exec(ctx, `
			INSERT INTO customers (workspace_id, first_name, last_name, company, email, phone_number,
			                       street_address, city, state, zip_code, notes, status, price_level)
			SELECT $1::bigint, $2::text, $3::text, $4::text, $5::text, $6::text, $7, $8, $9, $10, $11, $12, $13
			WHERE NOT EXISTS (
				SELECT 1 FROM customers
				WHERE workspace_id = $1::bigint
				  AND lower(COALESCE(NULLIF(TRIM(first_name || ' ' || last_name), ''), company)) =
				      lower(COALESCE(NULLIF(TRIM($2::text || ' ' || $3::text), ''), $4::text))
				  AND (phone_number = '' OR $6::text = '' OR phone_number = $6::text)
				  AND (email = '' OR $5::text = '' OR lower(email) = lower($5::text)))
			ON CONFLICT DO NOTHING`,
			workspaceID, c.FirstName, c.LastName, c.Company, c.Email, c.PhoneNumber,
			c.Street, c.City, c.State, c.ZipCode, c.Notes, c.Status, domain.PriceLevelRetail)
		if err != nil {
			return 0, fmt.Errorf("add customer list: %w", err)
		}
		added += int(tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return added, nil
}

// CustomersWithListOrders are the named customers who already have an order
// from a list on that day, so a list that grew by a line can be noticed.
func (r *ListImportRepository) CustomersWithListOrders(ctx context.Context, workspaceID int, day time.Time) (map[int]bool, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT DISTINCT o.customer_id FROM orders o JOIN customers c ON c.id = o.customer_id
		WHERE o.workspace_id = $1 AND o.order_date = $2::date AND o.client_token LIKE 'list-%'
		  AND o.status <> 'cancelled' AND NOT c.is_walk_in`, workspaceID, day)
	if err != nil {
		return nil, fmt.Errorf("orders from lists: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("orders from lists: %w", err)
	}
	out := map[int]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
