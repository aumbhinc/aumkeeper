package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"aumkeeper/internal/config"
	"aumkeeper/internal/export"

	"github.com/jackc/pgx/v5"
)

// ExportTable is one CSV file in a business's data export (#62).
type ExportTable = export.Table

// exportQuery reads one table for one workspace ($1). Every column is
// cast to text so the CSV shows exactly what's stored. Staff SSNs are
// never exported, not even the last four digits.
type exportQuery struct {
	name    string
	columns []string
	from    string // FROM ... WHERE ..., using $1 for the workspace
	order   string
}

var exportQueries = []exportQuery{
	{"business_settings", []string{"w.country", "w.time_zone", "w.tax_name", "w.tax_number", "w.sales_tax_rate", "w.prices_include_tax",
		"f.tax_registration", "f.no_tax_price", "f.purchase_tax", "f.year_start_month", "f.year_start_day", "f.confirmed_at", "f.confirmed_label", "w.currency"},
		"FROM workspaces w LEFT JOIN business_finance_settings f ON f.workspace_id = w.id WHERE w.id = $1", "w.id"},
	{"business_settings_changes", []string{"id", "changed_at", "actor_label", "actor_role", "field", "old_value", "new_value"},
		"FROM business_finance_changes WHERE workspace_id = $1", "id"},
	{"customers", []string{"id", "first_name", "last_name", "company", "email", "phone_number", "street_address", "city", "state", "zip_code", "price_level", "status", "notes", "created_at"},
		"FROM customers WHERE workspace_id = $1", "id"},
	{"products", []string{"id", "sku", "name", "brand", "category", "description", "unit", "price", "wholesale_price", "cost", "stock_quantity", "reorder_level", "status", "created_at"},
		"FROM products WHERE workspace_id = $1", "id"},
	// Left out of the export while the business has none, see ExportWorkspace.
	{"tax_categories", []string{"id", "name", "kind", "rate", "active", "created_at", "updated_at"},
		"FROM tax_categories WHERE workspace_id = $1", "id"},
	{"orders", []string{"id", "number", "customer_id", "order_date", "status", "subtotal", "discount", "tax_rate", "tax", "total", "notes", "created_at"},
		"FROM orders WHERE workspace_id = $1", "id"},
	{"order_items", []string{"i.id", "i.order_id", "i.product_id", "i.sku", "i.name", "i.quantity", "i.unit_price", "i.discount", "i.line_total", "i.price_note", "i.unit_cost_snapshot", "i.pack_units", "i.pack_id"},
		"FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1", "i.id"},
	{"sale_reversals", []string{"r.id", "r.order_id", "r.kind", "r.reversal_date", "r.reason", "r.actor_email", "r.net_cents", "r.tax_cents", "r.created_at"},
		"FROM sale_reversals r JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1", "r.id"},
	{"sale_reversal_items", []string{"i.reversal_id", "i.item_id", "i.quantity", "i.restocked", "i.cost_cents"},
		"FROM sale_reversal_items i JOIN sale_reversals r ON r.id = i.reversal_id JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1", "i.reversal_id, i.item_id"},
	{"sale_reversal_tenders", []string{"t.reversal_id", "t.payment_id", "t.method", "t.amount_cents"},
		"FROM sale_reversal_tenders t JOIN sale_reversals r ON r.id = t.reversal_id JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1", "t.reversal_id, t.payment_id"},
	{"cash_drawer_days", []string{"business_date", "opening_cents", "opened_at", "opened_by", "closed_at", "closed_by", "close_record"},
		"FROM cash_drawer_days WHERE workspace_id = $1", "business_date"},
	{"cash_drawer_movements", []string{"id", "business_date", "kind", "cents", "reason", "recorded_at", "recorded_by"},
		"FROM cash_drawer_movements WHERE workspace_id = $1", "id"},
	{"invoices", []string{"id", "number", "order_id", "issue_date", "due_date", "amount", "amount_paid", "status", "paid_on", "created_at"},
		"FROM invoices WHERE workspace_id = $1", "id"},
	{"invoice_payments", []string{"id", "invoice_id", "paid_on", "amount", "method", "reference", "note", "recorded_by_email", "created_at"},
		"FROM invoice_payments WHERE workspace_id = $1", "id"},
	// Quote requests from the online store. The form token stays out.
	{"quote_requests", []string{"id", "product_id", "product_name", "name", "email", "phone", "message", "status", "created_at", "updated_at"},
		"FROM service_inquiries WHERE workspace_id = $1", "id"},
	{"income_and_expenses", []string{"id", "entry_date", "kind", "category", "description", "amount", "created_at"},
		"FROM ledger_entries WHERE workspace_id = $1", "id"},
	{"suppliers", []string{"id", "name", "contact_name", "email", "phone", "terms", "lead_time_days", "notes", "archived_at", "created_at"},
		"FROM suppliers WHERE workspace_id = $1", "id"},
	{"purchase_orders", []string{"id", "number", "supplier_id", "status", "expected_on", "note", "approved_at", "sent_at", "cancelled_at", "created_at", "updated_at"},
		"FROM purchase_orders WHERE workspace_id = $1", "id"},
	{"purchase_order_items", []string{"id", "po_id", "product_id", "ordered_units", "unit_cost_cents", "received_units", "cancelled_units"},
		"FROM purchase_order_lines WHERE workspace_id = $1", "po_id, id"},
	{"staff", []string{"id", "employee_code", "first_name", "middle_name", "last_name", "job_role", "email", "phone_number", "street_address", "city", "state", "zip_code", "wage", "payment_frequency", "status", "notes", "created_at"},
		"FROM staff WHERE workspace_id = $1", "id"},
	{"time_entries", []string{"t.id", "t.staff_id", "t.clock_in", "t.clock_out"},
		"FROM time_entries t JOIN staff s ON s.id = t.staff_id WHERE s.workspace_id = $1", "t.id"},
	{"tasks", []string{"id", "staff_id", "title", "notes", "kind", "priority", "status", "due_date", "created_at", "completed_at", "cancelled_at", "cancel_reason"},
		"FROM tasks WHERE workspace_id = $1", "id"},
	{"task_issues", []string{"i.id", "i.task_id", "i.title", "i.resolved"},
		"FROM task_issues i JOIN tasks t ON t.id = i.task_id WHERE t.workspace_id = $1", "i.task_id, i.id"},
	{"task_comments", []string{"c.id", "c.task_id", "c.author", "c.body", "c.created_at"},
		"FROM task_comments c JOIN tasks t ON t.id = c.task_id WHERE t.workspace_id = $1", "c.task_id, c.id"},
	{"customer_documents", []string{"d.id", "d.customer_id", "d.kind", "d.title", "d.number", "d.issuing_state", "d.expires_on", "d.file_name", "d.source", "d.verified_at", "d.created_at"},
		"FROM customer_documents d WHERE d.workspace_id = $1", "d.customer_id, d.id"},
	{"checklists", []string{"id", "name", "position", "archived", "created_at"},
		"FROM checklists WHERE workspace_id = $1", "id"},
	{"checklist_items", []string{"i.id", "i.checklist_id", "i.title", "i.position", "i.archived"},
		"FROM checklist_items i JOIN checklists c ON c.id = i.checklist_id WHERE c.workspace_id = $1", "i.checklist_id, i.id"},
	{"checklist_ticks", []string{"t.item_id", "t.day", "t.done_by_name", "t.done_at"},
		"FROM checklist_ticks t JOIN checklist_items i ON i.id = t.item_id JOIN checklists c ON c.id = i.checklist_id WHERE c.workspace_id = $1", "t.day, t.item_id"},
	{"launch_guides", []string{"id", "start_date", "outcome", "decision", "decision_note", "reviewed_at", "review_task_id", "created_at"},
		"FROM launch_guides WHERE workspace_id = $1", "id"},
	{"launch_guide_steps", []string{"guide_id", "day", "task_id"},
		"FROM launch_guide_steps WHERE workspace_id = $1", "guide_id, day"},
	{"pricing_checks", []string{"id", "created_email", "created_at", "label", "price_cents", "unit_cost_cents", "fixed_cents", "units", "costs_verified_at", "costs_note", "test_price_cents", "compared_at", "decision", "decision_note", "decided_at", "plan_price_cents", "plan_updated_at"},
		"FROM pricing_checks WHERE workspace_id = $1", "id"},
	{"support_cases", []string{"id", "customer_id", "customer_name", "order_id", "kind", "subject", "details", "status", "assigned_to", "due_date", "resolution", "resolved_at", "reopened_count", "reopened_at", "opened_by", "created_at", "updated_at"},
		"FROM support_cases WHERE workspace_id = $1", "id"},
	{"support_case_events", []string{"id", "case_id", "kind", "body", "actor_id", "actor_name", "created_at"},
		"FROM support_case_events WHERE workspace_id = $1", "id"},
	{"workspace_targets", []string{"id", "measure", "baseline_cents", "target_cents", "budget_cents", "period_start", "period_end", "owner_user_id", "status", "approved_by", "approved_at", "created_by", "created_at", "updated_at"},
		"FROM workspace_targets WHERE workspace_id = $1", "id"},
	{"workspace_target_changes", []string{"id", "target_id", "action", "changed_by", "old_target_cents", "new_target_cents", "old_budget_cents", "new_budget_cents", "reason", "created_at"},
		"FROM workspace_target_changes WHERE workspace_id = $1", "id"},
	{"ratings", []string{"id", "kind", "task_id", "staff_id", "staff_name", "task_title", "completion", "quality", "timeliness", "consistency", "training", "overall", "on_time", "comment", "reviewer_name", "rated_on", "reviewed_at"},
		"FROM task_reviews WHERE workspace_id = $1", "id"},
}

type extraColumn struct{ column, usual string }

// exportExtras are more last columns for a file, each left out while every
// row holds its usual value and nothing follows it, so the file of a business
// that doesn't use them stays as it was. orders.tax_inclusive: the tax is
// inside the total, not added. orders.tax_removed: how much of the discount
// is tax taken out of the price of a sale with no tax.
var exportExtras = map[string][]extraColumn{
	"orders":   {{"tax_inclusive", "false"}, {"tax_removed", "0.00"}},
	"invoices": {{"seller_tax_number", ""}},
}

// categoryColumns are more last columns for a business that has made a tax
// category (#1536): the category of each product, and how each line and
// return was taxed. "x AS name" is a value and its heading.
var categoryColumns = map[string][]string{
	"products":            {"(SELECT c.name FROM tax_categories c WHERE c.workspace_id = products.workspace_id AND c.id = tax_category_id) AS tax_category"},
	"order_items":         {"i.tax_category", "i.tax_kind", "i.tax_rate", "i.net_cents", "i.tax_cents"},
	"sale_reversal_items": {"i.net_cents", "i.tax_cents"},
}

// dropUsualColumn removes the last column when all its values are usual.
func dropUsualColumn(t ExportTable, usual string) ExportTable {
	last := len(t.Header) - 1
	for _, row := range t.Rows {
		if row[last] != usual {
			return t
		}
	}
	t.Header = t.Header[:last]
	for i := range t.Rows {
		t.Rows[i] = t.Rows[i][:last]
	}
	return t
}

// ExportWorkspace reads every table in exportQueries for one workspace.
func ExportWorkspace(ctx context.Context, r *Repositories, workspaceID int) ([]ExportTable, error) {
	// Read parent and child records from the same snapshot while staff keep working.
	tx, err := r.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("start workspace export: %w", err)
	}
	defer tx.Rollback(ctx)

	var categories bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tax_categories WHERE workspace_id = $1)`, workspaceID).Scan(&categories); err != nil {
		return nil, fmt.Errorf("export tax categories: %w", err)
	}

	var out []ExportTable
	for _, q := range exportQueries {
		if q.name == "tax_categories" && !categories {
			continue
		}
		extras := exportExtras[q.name]
		q.columns = q.columns[:len(q.columns):len(q.columns)]
		for _, e := range extras {
			q.columns = append(q.columns, e.column)
		}
		if categories {
			q.columns = append(q.columns, categoryColumns[q.name]...)
		}
		cols := make([]string, len(q.columns))
		header := make([]string, len(q.columns))
		for i, c := range q.columns {
			c, name, named := strings.Cut(c, " AS ")
			cols[i], header[i] = c+"::text", name
			if !named {
				header[i] = c[strings.LastIndex(c, ".")+1:]
			}
		}
		sql := "SELECT " + strings.Join(cols, ", ") + " " + q.from + " ORDER BY " + q.order
		rows, err := tx.Query(ctx, sql, workspaceID)
		if err != nil {
			return nil, fmt.Errorf("export %s: %w", q.name, err)
		}
		t := ExportTable{Name: q.name, Header: header}
		for rows.Next() {
			vals := make([]*string, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, fmt.Errorf("export %s: %w", q.name, err)
			}
			row := make([]string, len(vals))
			for i, v := range vals {
				if v != nil {
					row[i] = *v
				}
			}
			t.Rows = append(t.Rows, row)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("export %s: %w", q.name, err)
		}
		for i := len(extras) - 1; i >= 0; i-- {
			before := len(t.Header)
			if t = dropUsualColumn(t, extras[i].usual); len(t.Header) == before {
				break
			}
		}
		out = append(out, t)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("finish workspace export: %w", err)
	}
	return out, nil
}

// ErrPlanActive: a business with a running paid plan can't be deleted
// until the plan is cancelled, so nobody is charged for a deleted
// business.
var ErrPlanActive = errors.New("cancel the paid plan before deleting the business")

// DeleteWorkspace removes a business and everything in it, in one
// transaction. People's sign-ins are kept (they may belong to other
// businesses); only their membership here goes. A row in
// workspace_deletions records that it happened and who did it, with none
// of the business's data.
func DeleteWorkspace(ctx context.Context, r *Repositories, workspaceID int, deletedBy string) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	defer tx.Rollback(ctx)

	var status string
	// The plan's status as of now: an in-person plan whose paid days and
	// grace period are over has ended, even if its stored status still
	// says active (#542).
	err = tx.QueryRow(ctx, `SELECT COALESCE(`+effectiveStatus("s", "NOW()")+`, 'canceled')
		FROM workspaces w LEFT JOIN subscriptions s ON s.workspace_id = w.id
		WHERE w.id = $1 FOR UPDATE OF w`, workspaceID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	if status == "active" || status == "past_due" {
		return ErrPlanActive
	}

	// Posted journals are immutable except while their own business is
	// being deleted (migration 000042). SET LOCAL ends with the transaction.
	if _, err := tx.Exec(ctx, `SELECT set_config('aumkeeper.delete_workspace', $1, true)`, strconv.Itoa(workspaceID)); err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	// Tables that reference each other with RESTRICT or NO ACTION go first,
	// in this order; everything else cascades from the workspace.
	for _, q := range []string{
		`DELETE FROM invoices WHERE workspace_id = $1`,
		`DELETE FROM orders WHERE workspace_id = $1`,
		// Purchasing points at products, suppliers and order lines without a
		// cascade, so one purchase order used to block the delete (#1275).
		`DELETE FROM stock_receipts WHERE workspace_id = $1`,
		`DELETE FROM purchase_orders WHERE workspace_id = $1`,
		// Settlement records point at journals without a cascade (#546).
		`DELETE FROM bank_deposit_matches WHERE workspace_id = $1`,
		`DELETE FROM processor_settlements WHERE workspace_id = $1`,
		`DELETE FROM accounting_lines WHERE workspace_id = $1`,
		`DELETE FROM accounting_journals WHERE workspace_id = $1`,
		// Sessions pinned to this business end with it (sessions.workspace_id
		// cascades). Sign out its members' unpinned sessions too, so none of
		// them moves into another business they belong to (#547).
		`DELETE FROM sessions WHERE workspace_id IS NULL AND user_id IN (SELECT user_id FROM workspace_members WHERE workspace_id = $1)`,
		`DELETE FROM workspaces WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, workspaceID); err != nil {
			return fmt.Errorf("delete workspace: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_deletions (workspace_id, deleted_by) VALUES ($1, $2)`,
		workspaceID, deletedBy); err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	return tx.Commit(ctx)
}

// WorkspaceDataStore exports and deletes whole businesses.
type WorkspaceDataStore struct{ repos *Repositories }

func NewWorkspaceDataStore(r *Repositories) *WorkspaceDataStore { return &WorkspaceDataStore{repos: r} }

func (s *WorkspaceDataStore) Export(ctx context.Context, workspaceID int) ([]ExportTable, error) {
	return ExportWorkspace(ctx, s.repos, workspaceID)
}

func (s *WorkspaceDataStore) Delete(ctx context.Context, workspaceID int, deletedBy string) error {
	return DeleteWorkspace(ctx, s.repos, workspaceID, deletedBy)
}

// SetTimeZone updates the business calendar for its current owner.
func (s *WorkspaceDataStore) SetTimeZone(ctx context.Context, workspaceID, userID int, name string) error {
	if name != "" {
		if _, err := config.ParseBusinessLocation(name); err != nil {
			return err
		}
	}
	tag, err := s.repos.DB.Exec(ctx, `
		UPDATE workspaces SET time_zone = $3 WHERE id = $1 AND EXISTS (
			SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'
		)`, workspaceID, userID, name)
	if err != nil {
		return fmt.Errorf("update workspace time zone: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
