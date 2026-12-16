package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5"
)

// resolveLedgerAccounts returns the ID of each account in templates for
// the workspace, creating any that are missing, inside tx. A code a
// workspace already uses with a different group or normal side is an error,
// never silently reused, so a journal cannot post to the wrong kind of
// account.
func resolveLedgerAccounts(ctx context.Context, tx pgx.Tx, workspaceID int, templates []accounting.AccountTemplate) (map[string]int64, error) {
	ids := make(map[string]int64, len(templates))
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
			return nil, fmt.Errorf("resolve account %s: %w", account.Code, err)
		}
		ids[account.Code] = id
	}
	return ids, nil
}

// starterAccounts returns the starter-catalog templates with the given
// codes, in the order requested. An unknown code is a programming error.
func starterAccounts(codes ...string) []accounting.AccountTemplate {
	catalog := make(map[string]accounting.AccountTemplate)
	for _, a := range accounting.StarterCatalog() {
		catalog[a.Code] = a
	}
	out := make([]accounting.AccountTemplate, 0, len(codes))
	for _, code := range codes {
		a, ok := catalog[code]
		if !ok {
			panic("repository: unknown starter account " + code)
		}
		out = append(out, a)
	}
	return out
}
