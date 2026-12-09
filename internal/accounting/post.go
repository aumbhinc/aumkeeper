package accounting

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type DB interface {
	Begin(context.Context) (pgx.Tx, error)
}

type Line struct {
	AccountID   int64
	DebitCents  int64
	CreditCents int64
}

type Journal struct {
	WorkspaceID int64
	Date        time.Time
	SourceKey   string
	Description string
	Lines       []Line
}

func (j Journal) Validate() error {
	if j.WorkspaceID <= 0 || j.Date.IsZero() || strings.TrimSpace(j.SourceKey) == "" || len(j.Lines) < 2 {
		return errors.New("invalid journal header or insufficient lines")
	}
	var debit, credit big.Int
	for _, l := range j.Lines {
		if l.AccountID <= 0 || !((l.DebitCents > 0 && l.CreditCents == 0) || (l.CreditCents > 0 && l.DebitCents == 0)) {
			return errors.New("invalid journal line")
		}
		debit.Add(&debit, big.NewInt(l.DebitCents))
		credit.Add(&credit, big.NewInt(l.CreditCents))
	}
	if debit.Cmp(&credit) != 0 {
		return errors.New("unbalanced journal")
	}
	return nil
}

// SeedCatalog adds missing accounts without overwriting tenant customization.
func SeedCatalog(ctx context.Context, db DB, workspaceID int64) error {
	if workspaceID <= 0 {
		return errors.New("invalid workspace")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, a := range StarterCatalog() {
		_, err = tx.Exec(ctx, `INSERT INTO accounting_accounts (workspace_id,code,name,account_group,normal_side) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (workspace_id,code) DO NOTHING`, workspaceID, a.Code, a.Name, a.Group, a.NormalSide)
		if err != nil {
			return fmt.Errorf("seed account %s: %w", a.Code, err)
		}
	}
	return tx.Commit(ctx)
}

// Post atomically creates a balanced journal. Duplicate source keys fail closed.
// Callers must authorize the workspace and source event before invoking Post.
func Post(ctx context.Context, db DB, j Journal) (int64, error) {
	if err := j.Validate(); err != nil {
		return 0, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO accounting_journals (workspace_id,entry_date,source_key,description) VALUES ($1,$2,$3,$4) RETURNING id`, j.WorkspaceID, j.Date, j.SourceKey, j.Description).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create journal: %w", err)
	}
	for _, l := range j.Lines {
		tag, err := tx.Exec(ctx, `INSERT INTO accounting_lines (workspace_id,journal_id,account_id,debit_cents,credit_cents) SELECT $1,$2,id,$4,$5 FROM accounting_accounts WHERE workspace_id=$1 AND id=$3 AND active`, j.WorkspaceID, id, l.AccountID, l.DebitCents, l.CreditCents)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() != 1 {
			return 0, errors.New("account missing or inactive")
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE accounting_journals SET posted=true WHERE workspace_id=$1 AND id=$2`, j.WorkspaceID, id); err != nil {
		return 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return id, nil
}
