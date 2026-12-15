package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5"
)

// Opening cash adjustment (#831). Cash sales booked to 1100 before a
// workspace's first synced drawer open stay in Cash on hand, because the
// imprest float posts on top of them. The owner reviews that amount once
// and confirms it; the books then clear it to Opening balance equity (3190),
// dated the day before the anchor so it stays outside the till baseline.
// Nothing is posted automatically: moving cash history into equity is the
// owner's call, and the amount is shown to them first.
var (
	ErrOpeningNoAnchor = errors.New("open the cash drawer first; there is no synced drawer day yet")
	ErrOpeningChanged  = errors.New("cash on hand changed since you reviewed it; review the amount again")
)

// openingAdjustmentSource is the one source key a workspace ever uses for
// its opening adjustment, so a retried confirmation posts once.
const openingAdjustmentSource = "drawer-opening-adjustment"

// CashOpening is the cash history before the first synced drawer day.
type CashOpening struct {
	// Anchor is the first synced drawer day.
	Anchor time.Time
	// HistoryCents is the ledger balance of Cash on hand (1100) before the
	// anchor: positive means the books hold cash the till does not.
	HistoryCents int64
	// Adjusted is true once the owner has confirmed the adjustment.
	Adjusted bool
}

// readCashOpening reads the opening state inside tx.
func readCashOpening(ctx context.Context, tx pgx.Tx, ws int) (CashOpening, error) {
	var anchor *time.Time
	if err := tx.QueryRow(ctx, `SELECT MIN(business_date) FROM cash_drawer_ledger_days WHERE workspace_id = $1`, ws).Scan(&anchor); err != nil {
		return CashOpening{}, err
	}
	if anchor == nil {
		return CashOpening{}, ErrOpeningNoAnchor
	}
	out := CashOpening{Anchor: *anchor}
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted AND a.code = '1100' AND j.entry_date < $2`, ws, *anchor).Scan(&out.HistoryCents); err != nil {
		return CashOpening{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted)`,
		ws, openingAdjustmentSource).Scan(&out.Adjusted); err != nil {
		return CashOpening{}, err
	}
	return out, nil
}

// CashOpening reports the cash history before the first synced drawer day,
// for the owner to review before confirming AdjustCashOpening.
func (s *CashDrawerStore) CashOpening(ctx context.Context, ws int) (CashOpening, error) {
	tx, err := s.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return CashOpening{}, err
	}
	defer tx.Rollback(ctx)
	return readCashOpening(ctx, tx, ws)
}

// AdjustCashOpening clears the cash history before the first synced drawer
// day to Opening balance equity, once. confirmCents is the amount the owner
// reviewed (CashOpening.HistoryCents); if cash history changed since, nothing
// posts and ErrOpeningChanged is returned. A retried or repeated
// confirmation posts nothing and reports the adjustment as done.
func (s *CashDrawerStore) AdjustCashOpening(ctx context.Context, ws, actor int, confirmCents int64) (CashOpening, error) {
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return CashOpening{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, ws); err != nil {
		return CashOpening{}, err
	}
	var member int
	err = tx.QueryRow(ctx, `
		SELECT m.user_id FROM workspace_members m
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role IN ('owner', 'admin')
		FOR SHARE OF m`, ws, actor).Scan(&member)
	if errors.Is(err, pgx.ErrNoRows) {
		return CashOpening{}, ErrDrawerRole
	}
	if err != nil {
		return CashOpening{}, err
	}
	state, err := readCashOpening(ctx, tx, ws)
	if err != nil {
		return CashOpening{}, err
	}
	if state.Adjusted {
		return state, nil
	}
	if confirmCents != state.HistoryCents {
		return CashOpening{}, ErrOpeningChanged
	}
	if state.HistoryCents == 0 {
		return state, nil
	}
	ids, err := resolveLedgerAccounts(ctx, tx, ws, starterAccounts("1100", "3190"))
	if err != nil {
		return CashOpening{}, err
	}
	lines := []accounting.Line{{AccountID: ids["1100"]}, {AccountID: ids["3190"]}}
	if state.HistoryCents > 0 {
		lines[0].CreditCents, lines[1].DebitCents = state.HistoryCents, state.HistoryCents
	} else {
		lines[0].DebitCents, lines[1].CreditCents = -state.HistoryCents, -state.HistoryCents
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: state.Anchor.AddDate(0, 0, -1), SourceKey: openingAdjustmentSource,
		Description: "Cash history before the first synced drawer day", Lines: lines, PostedBy: int64(actor),
	}); err != nil {
		return CashOpening{}, fmt.Errorf("post opening adjustment: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CashOpening{}, err
	}
	state.HistoryCents, state.Adjusted = 0, true
	return state, nil
}
