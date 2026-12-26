package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Drawer journals (#546): the opening float, paid-ins, pay-outs and the
// cash over/short at close post inside the drawer action's own
// transaction, so ledger cash on hand moves with the drawer. Cash is the
// same account cash tenders debit (posAccounts' 1100). Each event has one
// source key, so a retried action posts once.
var drawerAccountTemplates = []accounting.AccountTemplate{
	{Code: "1131", Name: "Cash drawer transfers clearing", Group: 1, NormalSide: "debit"},
	{Code: "6235", Name: "Cash over and short", Group: 6, NormalSide: "debit"},
}

// drawerAccounts resolves the drawer's accounts in tx, creating any that
// are missing, the way posAccounts does for sales.
func drawerAccounts(ctx context.Context, tx pgx.Tx, workspaceID int) (accounting.DrawerAccounts, error) {
	templates := append([]accounting.AccountTemplate(nil), drawerAccountTemplates...)
	for _, account := range accounting.StarterCatalog() {
		if account.Code == "1100" {
			templates = append(templates, account)
		}
	}
	ids := make(map[string]int64, len(templates))
	for _, account := range templates {
		if _, err := tx.Exec(ctx, `
			INSERT INTO accounting_accounts (workspace_id,code,name,account_group,normal_side)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT (workspace_id,code) DO NOTHING`,
			workspaceID, account.Code, account.Name, account.Group, account.NormalSide); err != nil {
			return accounting.DrawerAccounts{}, err
		}
		var id int64
		if err := tx.QueryRow(ctx, `
			SELECT id FROM accounting_accounts
			WHERE workspace_id = $1 AND code = $2 AND account_group = $3 AND normal_side = $4 AND active`,
			workspaceID, account.Code, account.Group, account.NormalSide).Scan(&id); err != nil {
			return accounting.DrawerAccounts{}, fmt.Errorf("resolve drawer account %s: %w", account.Code, err)
		}
		ids[account.Code] = id
	}
	return accounting.DrawerAccounts{Cash: ids["1100"], Transfers: ids["1131"], OverShort: ids["6235"]}, nil
}

// postDrawer posts one drawer event dated on its business day.
func postDrawer(ctx context.Context, tx pgx.Tx, ws, actor int, day time.Time, source, description string,
	build func(accounting.DrawerAccounts) ([]accounting.Line, error)) error {
	accounts, err := drawerAccounts(ctx, tx, ws)
	if err != nil {
		return err
	}
	lines, err := build(accounts)
	if err != nil || len(lines) == 0 {
		return err
	}
	_, err = accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: day, SourceKey: source, Description: description,
		Lines: lines, PostedBy: int64(actor),
	})
	return err
}

// postDrawerFloat keeps ledger cash equal to the till (imprest model).
// The float is not new money each morning: the cash already in the till
// is whatever the ledger holds since the first synced day (the anchor),
// so only the difference between this float and that balance posts.
//
//   - First synced open (no earlier anchor): the whole float posts as
//     Dr 1100 / Cr 1131 and the day becomes the anchor. Cash history
//     before the anchor, including days opened before this shipped, is
//     left alone.
//   - Later open: delta = float - (1100 balance dated anchor..day-1).
//     That balance is the till as last counted (close posts the over or
//     short, so it equals the count), plus sales, pay-outs and paid-ins
//     since, plus any cash a future deposit entry removed. A float kept
//     overnight gives delta 0 and posts nothing. Cash taken out of the
//     till posts Dr 1131 / Cr 1100; extra cash put in posts the reverse.
//   - A day that is not after the latest synced day (a day before the
//     anchor, or a gap day opened late) is history: its float, pay-outs,
//     paid-ins and variance post nothing, because a later counted float
//     already re-pegged 1100 and posting them again would double count
//     (#831). Cash before the anchor is cleared by the owner confirmed
//     opening adjustment (AdjustCashOpening), and cash recorded or removed
//     for those days later by a further confirmed adjustment (#1657). They
//     are dated before the anchor, so the baseline never counts them.
//   - A day that is never closed posts no variance; the difference between
//     its expected cash and the next float lands in 1131 (cash moved to or
//     from the till), not 6235, because nobody counted the drawer.
//
// Only till journals count toward the baseline (drawerBaselineSources), so a
// payment, bill or opening balance that a user posts to 1100 outside the
// till cannot shift the next float (#831).
//
// The caller runs it only for the request that created the day, so a
// retried open never posts twice.
func postDrawerFloat(ctx context.Context, tx pgx.Tx, ws, actor int, day time.Time, cents int64) error {
	var anchor, latest *time.Time
	if err := tx.QueryRow(ctx, `SELECT MIN(business_date), MAX(business_date) FROM cash_drawer_ledger_days WHERE workspace_id = $1`, ws).
		Scan(&anchor, &latest); err != nil {
		return err
	}
	delta := cents
	if anchor != nil {
		if day.Before(*anchor) || !day.After(*latest) {
			return nil
		}
		var till int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
			FROM accounting_lines l
			JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
			JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
			WHERE l.workspace_id = $1 AND j.posted AND a.code = '1100'
			  AND j.entry_date >= $2 AND j.entry_date < $3
			  AND `+drawerBaselineSources, ws, *anchor, day).Scan(&till); err != nil {
			return err
		}
		delta = cents - till
	}
	if _, err := tx.Exec(ctx, `INSERT INTO cash_drawer_ledger_days (workspace_id,business_date) VALUES ($1,$2) ON CONFLICT DO NOTHING`,
		ws, day.Format(time.DateOnly)); err != nil {
		return err
	}
	if delta == 0 {
		return nil
	}
	return postDrawer(ctx, tx, ws, actor, day, "drawer-float:"+day.Format(time.DateOnly), "Cash drawer opening float",
		func(a accounting.DrawerAccounts) ([]accounting.Line, error) {
			if delta < 0 {
				return accounting.DrawerCashOutLines(a, -delta)
			}
			return accounting.DrawerCashInLines(a, delta)
		})
}

// drawerBaselineSources limits the till baseline to journals the till
// itself produces: counter sales and their reversals, cash invoice payments
// taken at the counter and their reversals (the drawer's expected cash counts
// them as till cash), and drawer events. Vendor payments and opening balances
// that name 1100 are not till movements. The baseline sums account 1100 lines
// only, and non-cash invoice payments post to clearing 1141, so these prefixes
// cannot pull in non-cash tenders.
const drawerBaselineSources = `(j.source_key LIKE 'pos-sale:%' OR j.source_key LIKE 'pos-reversal:%' OR j.source_key LIKE 'invoice-payment:%' OR j.source_key LIKE 'invoice-payment-reversal:%' OR j.source_key LIKE 'drawer-%')`

// drawerDayInLedger reports whether the day's float was reconciled with
// the ledger. Pay-outs, paid-ins and variance of any other day are history
// (see postDrawerFloat) and post nothing.
func drawerDayInLedger(ctx context.Context, tx pgx.Tx, ws int, day time.Time) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cash_drawer_ledger_days WHERE workspace_id = $1 AND business_date = $2)`,
		ws, day.Format(time.DateOnly)).Scan(&ok)
	return ok, err
}

func postDrawerMovement(ctx context.Context, tx pgx.Tx, ws, actor int, day time.Time, id int, kind string, cents int64) error {
	if ok, err := drawerDayInLedger(ctx, tx, ws, day); err != nil || !ok {
		return err
	}
	build := func(a accounting.DrawerAccounts) ([]accounting.Line, error) {
		return accounting.DrawerCashInLines(a, cents)
	}
	description := "Cash drawer paid in"
	if kind == "paid_out" {
		build = func(a accounting.DrawerAccounts) ([]accounting.Line, error) {
			return accounting.DrawerCashOutLines(a, cents)
		}
		description = "Cash drawer pay-out"
	}
	return postDrawer(ctx, tx, ws, actor, day, fmt.Sprintf("drawer-movement:%d", id), description, build)
}

// postDrawerVariance posts the cash tender's over/short from a closed
// drawer's record.
func postDrawerVariance(ctx context.Context, tx pgx.Tx, ws, actor int, d domain.CashDrawer) error {
	if ok, err := drawerDayInLedger(ctx, tx, ws, d.Date); err != nil || !ok {
		return err
	}
	for _, t := range d.Tenders {
		if t.Method != domain.PayCash || t.Counted == t.Expected {
			continue
		}
		return postDrawer(ctx, tx, ws, actor, d.Date, "drawer-close:"+d.Date.Format(time.DateOnly), "Cash drawer over/short at close",
			func(a accounting.DrawerAccounts) ([]accounting.Line, error) {
				return accounting.DrawerVarianceLines(a, t.Expected, t.Counted)
			})
	}
	return nil
}
