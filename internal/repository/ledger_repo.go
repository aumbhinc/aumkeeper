package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// One-time form keys (#1314): a form submitted twice records once.
var (
	ErrFormKey = errors.New("form key is malformed")
	// ErrFormKeyUsed: the key already recorded something with other
	// values. Nothing is saved, and the first record is never reported as
	// this one.
	ErrFormKeyUsed = errors.New("form key was used for a different entry")
)

type LedgerRepository interface {
	// Create stores a manual entry. With e.RequestKey set, an exact repeat
	// returns the first entry and adds nothing; ErrFormKeyUsed when the
	// key recorded different values, ErrFormKey when it is malformed. A new
	// entry dated in a closed period is accounting.ErrPeriodClosed.
	Create(ctx context.Context, e domain.LedgerEntry, createdBy int) (domain.LedgerEntry, error)
	// List returns manual entries, invoice payments (as income, category
	// "Sales") and paid pay runs (as expenses, category "Payroll"), dated
	// when paid, between from and to inclusive, newest first.
	List(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.LedgerEntry, error)
	// Delete removes a manual entry and reverses what it posted. ErrNotFound
	// if it is not in the workspace; accounting.ErrPeriodClosed if its date is
	// closed.
	Delete(ctx context.Context, workspaceID, id, by int) error
	// Categories returns the workspace's categories in use, by kind.
	Categories(ctx context.Context, workspaceID int) (income, expense []string, err error)
	// SellsFood reports whether the workspace has a made-to-order product.
	SellsFood(ctx context.Context, workspaceID int) (bool, error)
}

type ledgerRepository struct {
	repos *Repositories
}

func NewLedgerRepository(r *Repositories) LedgerRepository {
	return &ledgerRepository{repos: r}
}

func (r *ledgerRepository) SellsFood(ctx context.Context, workspaceID int) (sells bool, err error) {
	err = r.repos.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = $1 AND NOT track_stock)`, workspaceID).Scan(&sells)
	if err != nil {
		return false, fmt.Errorf("read food products: %w", err)
	}
	return sells, nil
}

func (r *ledgerRepository) Create(ctx context.Context, e domain.LedgerEntry, createdBy int) (domain.LedgerEntry, error) {
	var by any
	if createdBy > 0 {
		by = createdBy
	}
	if e.RequestKey != "" {
		if !validReceiptKey(e.RequestKey) {
			return domain.LedgerEntry{}, ErrFormKey
		}
		// Look first: a repeat must still succeed if, say, the books have
		// been closed since the entry was saved.
		if prior, err := r.byRequestKey(ctx, e); !errors.Is(err, ErrNotFound) {
			return prior, err
		}
	}
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.LedgerEntry{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// A second submit running at the same time waits here on the unique
	// index, inserts nothing, and reads the first one's entry below.
	err = tx.QueryRow(ctx, `
		INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount, created_by, request_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''))
		ON CONFLICT (workspace_id, request_key) WHERE request_key IS NOT NULL DO NOTHING
		RETURNING id, amount::float8`,
		e.WorkspaceID, e.Date, e.Kind, e.Category, e.Description, e.Amount, by, e.RequestKey,
	).Scan(&e.ID, &e.Amount)
	if errors.Is(err, pgx.ErrNoRows) && e.RequestKey != "" {
		prior, err := r.byRequestKey(ctx, e)
		if err != nil {
			return domain.LedgerEntry{}, fmt.Errorf("read repeated ledger entry: %w", err)
		}
		return prior, nil
	}
	if err != nil {
		return domain.LedgerEntry{}, fmt.Errorf("create ledger entry: %w", err)
	}
	// Only a new entry is refused in a closed period; the rollback removes it.
	if err := accounting.CheckPeriod(ctx, tx, int64(e.WorkspaceID), e.Date); err != nil {
		return domain.LedgerEntry{}, err
	}
	// Food reaches the books here or not at all (#1540): the entry and its
	// journal are saved together.
	if e.IsFoodPurchase() {
		if e.InBooks, err = postFoodPurchase(ctx, tx, e, createdBy); err != nil {
			return domain.LedgerEntry{}, fmt.Errorf("post food purchase: %w", err)
		}
	}
	if err := noteCreatedIn(ctx, tx, "ledger_entries", int(e.ID)); err != nil {
		return domain.LedgerEntry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.LedgerEntry{}, fmt.Errorf("commit: %w", err)
	}
	return e, nil
}

// byRequestKey returns e as already saved under its key in its workspace:
// ErrNotFound when the key is unused, ErrFormKeyUsed when the saved entry
// differs from e.
func (r *ledgerRepository) byRequestKey(ctx context.Context, e domain.LedgerEntry) (domain.LedgerEntry, error) {
	var same bool
	err := r.repos.DB.QueryRow(ctx, `
		SELECT id, entry_date = $3 AND kind = $4 AND category = $5 AND description = $6 AND amount = $7::numeric(14,2)
		  AND ($8 = '' OR NOT EXISTS (
		    SELECT 1 FROM accounting_journals j JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id AND l.credit_cents > 0
		    JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
		    WHERE j.workspace_id = ledger_entries.workspace_id AND j.source_key = 'food-purchase:' || ledger_entries.id AND a.code <> $8)),
		  EXISTS (SELECT 1 FROM accounting_journals j WHERE j.workspace_id = ledger_entries.workspace_id AND j.source_key = 'food-purchase:' || ledger_entries.id AND j.posted)
		FROM ledger_entries WHERE workspace_id = $1 AND request_key = $2`,
		e.WorkspaceID, e.RequestKey, e.Date, e.Kind, e.Category, e.Description, e.Amount, e.PaidFrom).Scan(&e.ID, &same, &e.InBooks)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return domain.LedgerEntry{}, ErrNotFound
	case err != nil:
		return domain.LedgerEntry{}, fmt.Errorf("read ledger key: %w", err)
	case !same:
		return domain.LedgerEntry{}, ErrFormKeyUsed
	}
	return e, nil
}

func (r *ledgerRepository) List(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.LedgerEntry, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, entry_date, kind, category, description, amount::float8, 0, 0, 0
		FROM ledger_entries
		WHERE workspace_id = $1 AND entry_date BETWEEN $2 AND $3
		UNION ALL
		SELECT 0, e.business_date,
		       CASE WHEN e.reversal_id IS NULL THEN 'income' ELSE 'expense' END,
		       CASE WHEN e.reversal_id IS NULL THEN 'Sales' ELSE 'Sales reversals' END,
		       CASE WHEN e.reversal_id IS NULL THEN
		           'Payment for INV-' || LPAD(e.invoice_number::text, 4, '0') || ' · ' ||
		           COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company)
		       ELSE INITCAP(e.reversal_kind) || ' for ORD-' || LPAD(e.order_number::text, 4, '0') END ||
		       CASE WHEN e.reversal_id IS NOT NULL THEN ' (' || e.method || ')'
		         WHEN e.method = 'other' THEN ''
		         WHEN e.method = 'bank_transfer' THEN ' (bank transfer)'
		         WHEN e.method = 'zelle' THEN ' (Zelle)' WHEN e.method = 'venmo' THEN ' (Venmo)'
		         WHEN e.method = 'cashapp' THEN ' (Cash App)' WHEN e.method = 'paypal' THEN ' (PayPal)'
		         ELSE ' (' || e.method || ')' END,
		       (ABS(e.cents) / 100.0)::float8, e.invoice_id, e.invoice_number, 0
		FROM financial_tender_events e
		JOIN customers c ON c.id = e.customer_id AND c.workspace_id = e.workspace_id
		WHERE e.workspace_id = $1 AND e.business_date BETWEEN $2 AND $3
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

func (r *ledgerRepository) Delete(ctx context.Context, workspaceID, id, by int) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var day time.Time
	err = tx.QueryRow(ctx, `DELETE FROM ledger_entries WHERE id = $1 AND workspace_id = $2 RETURNING entry_date`, id, workspaceID).Scan(&day)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete ledger entry: %w", err)
	}
	if err := accounting.CheckPeriod(ctx, tx, int64(workspaceID), day); err != nil {
		return err
	}
	if err := unpostFoodPurchase(ctx, tx, workspaceID, id, by); err != nil {
		return fmt.Errorf("reverse food purchase: %w", err)
	}
	return tx.Commit(ctx)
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
