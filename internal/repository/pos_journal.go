package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// posAccounts resolves the accounts POS journals use, creating any that
// are missing, inside tx. Sales (#577) and their reversals use the same
// accounts, so a refund always unwinds the accounts its sale used.
func posAccounts(ctx context.Context, tx pgx.Tx, workspaceID int) (map[string]int64, error) {
	templates := []accounting.AccountTemplate{
		{Code: "4090", Name: "POS sales", Group: 4, NormalSide: "credit"},
		{Code: "1141", Name: "Recorded POS noncash tender clearing", Group: 1, NormalSide: "debit"},
	}
	for _, account := range accounting.StarterCatalog() {
		switch account.Code {
		case "1100", "1150", "1160", "2130", "5100", "5190":
			templates = append(templates, account)
		}
	}
	accounts := make(map[string]int64, len(templates))
	for _, account := range templates {
		if _, err := tx.Exec(ctx, `
			INSERT INTO accounting_accounts (workspace_id,code,name,account_group,normal_side)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT (workspace_id,code) DO NOTHING`,
			workspaceID, account.Code, account.Name, account.Group, account.NormalSide); err != nil {
			return nil, err
		}
		var id int64
		if err := tx.QueryRow(ctx, `
			SELECT id FROM accounting_accounts
			WHERE workspace_id = $1 AND code = $2 AND account_group = $3 AND normal_side = $4 AND active`,
			workspaceID, account.Code, account.Group, account.NormalSide).Scan(&id); err != nil {
			return nil, fmt.Errorf("resolve POS account %s: %w", account.Code, err)
		}
		accounts[account.Code] = id
	}
	return accounts, nil
}

// posSaleAccounts are a POS journal's revenue, tax, stock and receivable
// accounts.
func posSaleAccounts(accounts map[string]int64) accounting.SaleAccounts {
	return accounting.SaleAccounts{
		Revenue: accounts["4090"], TaxPayable: accounts["2130"], Inventory: accounts["1160"], COGS: accounts["5100"],
		Receivable: accounts["1150"],
	}
}

// posTender is the account a tender lands in: cash on hand for cash, the
// recorded noncash clearing account for every other method until bank
// and processor settlement are reconciled (Books 06).
func posTender(accounts map[string]int64, method string, cents int64) accounting.Tender {
	id := accounts["1141"]
	if method == domain.PayCash {
		id = accounts["1100"]
	}
	return accounting.Tender{AccountID: id, Cents: cents}
}

// postSale posts order orderID's sale journal inside the sale's own
// transaction (#577), from what was just stored: net and tax from the
// order, known cost from the cost snapshots of the items that left stock,
// tenders from its
// invoice's payments, and anything unpaid as a receivable. The source key
// is the one sale reversals look for, so a refund reverses this journal.
//
// A made-to-order dish posts no cost (founder decision on #1161, 23 Dec
// 2026). Its cost is the owner's estimate and nothing left Inventory.
// Reports use the estimate (readProfit). What the owner really pays for food
// is a Ledger expense (domain.FoodCategory, #1417), a cash record that posts
// no journal either: how food reaches these books needs an accountant first.
func postSale(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, day time.Time, actorID int) error {
	var net, tax int64
	var invoiceID int
	if err := tx.QueryRow(ctx, `
		SELECT ((o.total - o.tax) * 100)::bigint, (o.tax * 100)::bigint, i.id
		FROM orders o JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id
		WHERE o.workspace_id = $1 AND o.id = $2`, workspaceID, orderID).Scan(&net, &tax, &invoiceID); err != nil {
		return fmt.Errorf("sale journal: read sale: %w", err)
	}
	var cost int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM((unit_cost_snapshot * 100)::bigint * quantity * pack_units), 0)::bigint
		FROM order_items WHERE order_id = $1 AND unit_cost_snapshot IS NOT NULL AND stock_tracked`, orderID).Scan(&cost); err != nil {
		return fmt.Errorf("sale journal: cost: %w", err)
	}
	if net+tax+cost == 0 {
		return nil // nothing sold for anything and nothing it cost
	}
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT method, (amount * 100)::bigint FROM invoice_payments
		WHERE workspace_id = $1 AND invoice_id = $2 ORDER BY id`, workspaceID, invoiceID)
	if err != nil {
		return err
	}
	var tenders []accounting.Tender
	var paid int64
	for rows.Next() {
		var method string
		var cents int64
		if err := rows.Scan(&method, &cents); err != nil {
			rows.Close()
			return err
		}
		tenders = append(tenders, posTender(accounts, method, cents))
		paid += cents
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	lines, err := accounting.SaleLinesWithDue(posSaleAccounts(accounts), net, tax, cost, tenders, net+tax-paid)
	if err != nil {
		return fmt.Errorf("sale journal for order %d: %w", orderID, err)
	}
	_, err = accounting.Post(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: fmt.Sprintf("pos-sale:%d", orderID),
		Description: fmt.Sprintf("Counter sale, order %d", orderID), Lines: lines, PostedBy: int64(actorID),
	})
	return err
}
