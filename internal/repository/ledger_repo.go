package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

type LedgerRepository interface {
	Create(ctx context.Context, e domain.LedgerEntry, createdBy int) (domain.LedgerEntry, error)
	// List returns manual entries, invoice payments (as income, category
	// "Sales") and paid pay runs (as expenses, category "Payroll"), dated
	// when paid, between from and to inclusive, newest first.
	List(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.LedgerEntry, error)
	// Delete removes a manual entry. ErrNotFound if it is not in the workspace.
	Delete(ctx context.Context, workspaceID, id int) error
	// Categories returns the workspace's categories in use, by kind.
	Categories(ctx context.Context, workspaceID int) (income, expense []string, err error)
}

type ledgerRepository struct {
	repos *Repositories
}

func NewLedgerRepository(r *Repositories) LedgerRepository {
	return &ledgerRepository{repos: r}
}

func (r *ledgerRepository) Create(ctx context.Context, e domain.LedgerEntry, createdBy int) (domain.LedgerEntry, error) {
	var by any
	if createdBy > 0 {
		by = createdBy
	}
	if err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, amount::float8`,
		e.WorkspaceID, e.Date, e.Kind, e.Category, e.Description, e.Amount, by,
	).Scan(&e.ID, &e.Amount); err != nil {
		return domain.LedgerEntry{}, fmt.Errorf("create ledger entry: %w", err)
	}
	return e, nil
}

func (r *ledgerRepository) List(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.LedgerEntry, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, entry_date, kind, category, description, amount::float8, 0, 0, 0
		FROM ledger_entries
		WHERE workspace_id = $1 AND entry_date BETWEEN $2 AND $3
		UNION ALL
		SELECT 0, p.paid_on, 'income', 'Sales',
		       'Payment for ' || 'INV-' || LPAD(i.number::text, 4, '0') || ' · ' ||
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company) ||
		       CASE p.method
		         WHEN 'other' THEN ''
		         WHEN 'cash' THEN ' (cash)' WHEN 'card' THEN ' (card)' WHEN 'check' THEN ' (check)'
		         WHEN 'bank_transfer' THEN ' (bank transfer)' WHEN 'zelle' THEN ' (Zelle)'
		         WHEN 'venmo' THEN ' (Venmo)' WHEN 'cashapp' THEN ' (Cash App)' WHEN 'paypal' THEN ' (PayPal)'
		         ELSE '' END,
		       p.amount::float8, i.id, i.number, 0
		FROM invoice_payments p
		JOIN invoices i ON i.id = p.invoice_id AND i.workspace_id = p.workspace_id
		JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
		JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
		WHERE p.workspace_id = $1 AND i.status <> 'void' AND p.paid_on BETWEEN $2 AND $3
		UNION ALL
		SELECT 0, r.reversal_date, 'expense', 'Sales reversals',
		       INITCAP(r.kind) || ' for ORD-' || LPAD(o.number::text, 4, '0') || ' (' || t.method || ')',
		       (t.amount_cents / 100.0)::float8, i.id, i.number, 0
		FROM sale_reversal_tenders t
		JOIN sale_reversals r ON r.id = t.reversal_id
		JOIN orders o ON o.id = r.order_id
		JOIN invoice_payments p ON p.id = t.payment_id AND p.workspace_id = o.workspace_id
		JOIN invoices i ON i.id = p.invoice_id AND i.workspace_id = p.workspace_id AND i.order_id = o.id
		WHERE o.workspace_id = $1 AND r.reversal_date BETWEEN $2 AND $3
		UNION ALL
		SELECT 0, paid_on, 'expense', 'Payroll',
		       'Pay run ' || to_char(period_start, 'Mon FMDD') || ' – ' || to_char(period_end, 'Mon FMDD, YYYY'),
		       total_gross::float8, 0, 0, id
		FROM payroll_runs
		WHERE workspace_id = $1 AND status = 'paid' AND paid_on BETWEEN $2 AND $3
		ORDER BY 2 DESC, 1 DESC, 7 DESC, 9 DESC`, workspaceID, from, to)
	if err != nil {
		return nil, fmt.Errorf("list ledger: %w", err)
	}
	defer rows.Close()
	var out []domain.LedgerEntry
	for rows.Next() {
		e := domain.LedgerEntry{WorkspaceID: workspaceID}
		if err := rows.Scan(&e.ID, &e.Date, &e.Kind, &e.Category, &e.Description, &e.Amount, &e.InvoiceID, &e.InvoiceNumber, &e.PayrollRunID); err != nil {
			return nil, fmt.Errorf("scan ledger: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *ledgerRepository) Delete(ctx context.Context, workspaceID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `DELETE FROM ledger_entries WHERE id = $1 AND workspace_id = $2`, id, workspaceID)
	if err != nil {
		return fmt.Errorf("delete ledger entry: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *ledgerRepository) Categories(ctx context.Context, workspaceID int) (income, expense []string, err error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT DISTINCT kind, category FROM ledger_entries WHERE workspace_id = $1 ORDER BY kind, category`, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("categories: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, cat string
		if err := rows.Scan(&kind, &cat); err != nil {
			return nil, nil, fmt.Errorf("scan category: %w", err)
		}
		if kind == domain.LedgerIncome {
			income = append(income, cat)
		} else {
			expense = append(expense, cat)
		}
	}
	return income, expense, rows.Err()
}
