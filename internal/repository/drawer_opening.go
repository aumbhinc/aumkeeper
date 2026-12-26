package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5"
)

// Opening cash adjustment (#831, #1657). Cash sales booked to 1100 before a
// workspace's first synced drawer open stay in Cash on hand, because the
// imprest float posts on top of them. The owner reviews that amount and
// confirms it; the books then clear it to Opening balance equity (3190),
// dated the day before the anchor so it stays outside the till baseline.
//
// Cash can still be recorded or removed for a day before the anchor after
// that (a late invoice payment, a payment removed as a correction). The
// first counted float already holds that cash, so it leaves Cash on hand
// off from the till again, and no later drawer day sees it (#1657). The
// difference shows on the page again, and the owner confirms a further
// adjustment for it: a new posted entry with its own source key, never a
// change to an earlier one. Every adjustment is listed on the page.
//
// Nothing is posted automatically: moving cash history into equity is the
// owner's call, and the amount is shown to them first.
var (
	ErrOpeningNoAnchor = errors.New("open the cash drawer first; there is no synced drawer day yet")
	ErrOpeningChanged  = errors.New("cash on hand changed since you reviewed it; review the amount again")
)

// openingAdjustmentSource is the source key of a workspace's first opening
// adjustment. Later ones add ":<n>", n counting from 2, so a retried
// confirmation of the same review posts once.
const openingAdjustmentSource = "drawer-opening-adjustment"

func openingAdjustmentKey(n int) string {
	if n <= 1 {
		return openingAdjustmentSource
	}
	return fmt.Sprintf("%s:%d", openingAdjustmentSource, n)
}

// OpeningAdjustment is one posted opening adjustment.
type OpeningAdjustment struct {
	PostedAt time.Time
	// Cents is what the entry removed from Cash on hand; negative when it
	// added cash.
	Cents int64
}

// CashOpening is the cash history before the first synced drawer day.
type CashOpening struct {
	// Anchor is the first synced drawer day.
	Anchor time.Time
	// HistoryCents is the ledger balance of Cash on hand (1100) before the
	// anchor, after any adjustments: positive means the books hold cash the
	// till does not. It is what is left to adjust.
	HistoryCents int64
	// Adjusted is true once the owner has confirmed an adjustment.
	Adjusted bool
	// Adjustments are the posted adjustments, oldest first.
	Adjustments []OpeningAdjustment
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
	rows, err := tx.Query(ctx, `
		SELECT j.created_at, COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint
		FROM accounting_journals j
		JOIN accounting_lines l ON l.journal_id = j.id AND l.workspace_id = j.workspace_id
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id AND a.code = '1100'
		WHERE j.workspace_id = $1 AND j.posted AND (j.source_key = $2 OR j.source_key LIKE $2 || ':%')
		GROUP BY j.id, j.created_at
		ORDER BY j.id`, ws, openingAdjustmentSource)
	if err != nil {
		return CashOpening{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var a OpeningAdjustment
		if err := rows.Scan(&a.PostedAt, &a.Cents); err != nil {
			return CashOpening{}, err
		}
		out.Adjustments = append(out.Adjustments, a)
	}
	if err := rows.Err(); err != nil {
		return CashOpening{}, err
	}
	out.Adjusted = len(out.Adjustments) > 0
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

// AdjustCashOpening clears what is left of the cash history before the
// first synced drawer day to Opening balance equity. confirmCents is the
// amount the owner reviewed (CashOpening.HistoryCents) and seen the number
// of adjustments posted when they reviewed it (len(CashOpening.Adjustments)).
// If either changed since, nothing posts and ErrOpeningChanged is returned.
// With nothing left to adjust, a retried or repeated confirmation posts
// nothing and returns the current state.
func (s *CashDrawerStore) AdjustCashOpening(ctx context.Context, ws, actor int, confirmCents int64, seen int) (CashOpening, error) {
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
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role = 'owner'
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
	if state.HistoryCents == 0 {
		return state, nil
	}
	if confirmCents != state.HistoryCents || seen != len(state.Adjustments) {
		return CashOpening{}, ErrOpeningChanged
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
	description := "Cash history before the first synced drawer day"
	if state.Adjusted {
		description = "Cash recorded or removed later for days before the first synced drawer day"
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: state.Anchor.AddDate(0, 0, -1), SourceKey: openingAdjustmentKey(len(state.Adjustments) + 1),
		Description: description, Lines: lines, PostedBy: int64(actor),
	}); err != nil {
		return CashOpening{}, fmt.Errorf("post opening adjustment: %w", err)
	}
	if state, err = readCashOpening(ctx, tx, ws); err != nil {
		return CashOpening{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CashOpening{}, err
	}
	return state, nil
}
