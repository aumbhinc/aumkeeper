package accounting

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Books 01 (#574): the chart of accounts, its eight groups, custom
// subaccounts, archival and balances as of a date.

// GroupNames are the eight account groups, in order.
var GroupNames = map[int]string{
	GroupAssets: "Assets", GroupLiabilities: "Liabilities", GroupEquity: "Equity", GroupRevenue: "Revenue",
	GroupCostOfGoods: "Cost of goods sold", GroupOperatingExpense: "Operating expenses",
	GroupOtherIncome: "Other income", GroupOtherExpense: "Other expenses",
}

// GroupNormalSide is the side a group's total is stated on. Accounts on
// the other side within a group (accumulated depreciation, owner draws,
// sales returns) are contra accounts and reduce the group's total.
func GroupNormalSide(group int) string {
	switch group {
	case GroupAssets, GroupCostOfGoods, GroupOperatingExpense, GroupOtherExpense:
		return "debit"
	}
	return "credit"
}

// Account is one account of a business's chart.
type Account struct {
	ID         int64
	Code       string
	Name       string
	Group      int
	NormalSide string
	ParentID   int64
	Active     bool
}

// Chart errors.
var (
	ErrDuplicateCode = errors.New("accounting: another account already has that code")
	ErrParentCycle   = errors.New("accounting: that parent would put the account inside itself")
	ErrParentGroup   = errors.New("accounting: a parent account must be in the same group, in this business")
	ErrUsedIdentity  = errors.New("accounting: an account with postings keeps its code, group and side")
	ErrAccountInUse  = errors.New("accounting: an account with postings or subaccounts can be archived, not deleted")
	ErrBadAccount    = errors.New("accounting: invalid account")
)

var codeRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.\-]{0,19}$`)

// chartError maps the database's chart guards to errors people can act on.
func chartError(err error) error {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return err
	}
	switch {
	case pg.Code == "23505" && strings.Contains(pg.ConstraintName, "code"):
		return ErrDuplicateCode
	case pg.Code == "ZK001":
		return ErrParentCycle
	case pg.Code == "ZK002", pg.Code == "23503" && strings.Contains(pg.ConstraintName, "parent"):
		return ErrParentGroup
	case pg.Code == "ZK003":
		return ErrUsedIdentity
	case pg.Code == "23503":
		return ErrAccountInUse
	}
	return err
}

// chartWrite runs fn in a transaction after checking userID is an owner or
// admin of the business.
func chartWrite(ctx context.Context, db DB, workspaceID, userID int64, fn func(pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return chartError(err)
	}
	return chartError(tx.Commit(ctx))
}

// CreateAccount adds a custom account (or subaccount) to the chart.
func CreateAccount(ctx context.Context, db DB, workspaceID, userID int64, a Account) (Account, error) {
	a.Code, a.Name = strings.TrimSpace(a.Code), strings.TrimSpace(a.Name)
	if !codeRE.MatchString(a.Code) || a.Name == "" || utf8.RuneCountInString(a.Name) > 100 ||
		GroupNames[a.Group] == "" || (a.NormalSide != "debit" && a.NormalSide != "credit") || a.ParentID < 0 {
		return Account{}, ErrBadAccount
	}
	err := chartWrite(ctx, db, workspaceID, userID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side, parent_id)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, 0)) RETURNING id`,
			workspaceID, a.Code, a.Name, a.Group, a.NormalSide, a.ParentID).Scan(&a.ID)
	})
	if err != nil {
		return Account{}, err
	}
	a.Active = true
	return a, nil
}

// RenameAccount changes an account's name; its ID and code stay.
func RenameAccount(ctx context.Context, db DB, workspaceID, userID, id int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return ErrBadAccount
	}
	return chartWrite(ctx, db, workspaceID, userID, func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE accounting_accounts SET name = $3 WHERE workspace_id = $1 AND id = $2`, workspaceID, id, name))
	})
}

// SetParent moves an account under parentID (0 for the top level).
func SetParent(ctx context.Context, db DB, workspaceID, userID, id, parentID int64) error {
	return chartWrite(ctx, db, workspaceID, userID, func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE accounting_accounts SET parent_id = NULLIF($3, 0) WHERE workspace_id = $1 AND id = $2`,
			workspaceID, id, parentID))
	})
}

// ArchiveAccount stops new postings to an account. Its history and
// balances stay in every report.
func ArchiveAccount(ctx context.Context, db DB, workspaceID, userID, id int64) error {
	return chartWrite(ctx, db, workspaceID, userID, func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE accounting_accounts SET active = false, archived_at = COALESCE(archived_at, NOW())
			WHERE workspace_id = $1 AND id = $2`, workspaceID, id))
	})
}

// DeleteAccount removes an account that has never been used and has no
// subaccounts. Anything else must be archived.
func DeleteAccount(ctx context.Context, db DB, workspaceID, userID, id int64) error {
	return chartWrite(ctx, db, workspaceID, userID, func(tx pgx.Tx) error {
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM accounting_lines WHERE workspace_id = $1 AND account_id = $2)
			OR EXISTS (SELECT 1 FROM accounting_accounts WHERE workspace_id = $1 AND parent_id = $2)`, workspaceID, id).Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrAccountInUse
		}
		return one(tx.Exec(ctx, `DELETE FROM accounting_accounts WHERE workspace_id = $1 AND id = $2`, workspaceID, id))
	})
}

// one turns "no row changed" into ErrAccount.
func one(tag pgconn.CommandTag, err error) error {
	if err == nil && tag.RowsAffected() != 1 {
		return ErrAccount
	}
	return err
}

// Querier reads; a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AccountBalance is an account's balance as of a date, on its own normal
// side, in cents. Own counts its own postings; Rollup adds its
// subaccounts', stated on this account's side.
type AccountBalance struct {
	Account
	Debit, Credit int64 // own postings
	Own           int64
	Rollup        int64
}

// GroupTotal is a group's total, on the group's normal side, counting
// every posting once.
type GroupTotal struct {
	Group    int
	Name     string
	Accounts int
	Total    int64
}

// Balances returns every account of the business with its balance from
// posted journals dated on or before asOf, and the eight group totals.
// Group totals sum postings, not rollups, so subaccounts are never
// counted twice.
func Balances(ctx context.Context, q Querier, workspaceID int64, asOf time.Time) ([]AccountBalance, []GroupTotal, error) {
	day := time.Date(asOf.Year(), asOf.Month(), asOf.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := q.Query(ctx, `
		SELECT a.id, a.code, a.name, a.account_group, a.normal_side, COALESCE(a.parent_id, 0), a.active,
		       COALESCE(SUM(l.debit_cents), 0)::bigint, COALESCE(SUM(l.credit_cents), 0)::bigint
		FROM accounting_accounts a
		LEFT JOIN (accounting_lines l JOIN accounting_journals j
		           ON j.workspace_id = l.workspace_id AND j.id = l.journal_id AND j.posted AND j.entry_date <= $2)
		       ON l.workspace_id = a.workspace_id AND l.account_id = a.id
		WHERE a.workspace_id = $1
		GROUP BY a.id
		ORDER BY a.code`, workspaceID, day)
	if err != nil {
		return nil, nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AccountBalance, error) {
		var b AccountBalance
		err := r.Scan(&b.ID, &b.Code, &b.Name, &b.Group, &b.NormalSide, &b.ParentID, &b.Active, &b.Debit, &b.Credit)
		return b, err
	})
	if err != nil {
		return nil, nil, err
	}
	signed := func(side string, debit, credit int64) int64 {
		if side == "debit" {
			return debit - credit
		}
		return credit - debit
	}
	byID := make(map[int64]int, len(list))
	children := map[int64][]int64{}
	for i, b := range list {
		byID[b.ID] = i
		if b.ParentID != 0 {
			children[b.ParentID] = append(children[b.ParentID], b.ID)
		}
	}
	// net is debit minus credit over an account and its subaccounts.
	memo := map[int64]int64{}
	var net func(id int64, depth int) (int64, error)
	net = func(id int64, depth int) (int64, error) {
		if depth > 16 {
			return 0, ErrParentCycle
		}
		if v, ok := memo[id]; ok {
			return v, nil
		}
		b := list[byID[id]]
		v := b.Debit - b.Credit
		for _, c := range children[id] {
			cv, err := net(c, depth+1)
			if err != nil {
				return 0, err
			}
			v += cv
		}
		memo[id] = v
		return v, nil
	}
	totals := map[int]*GroupTotal{}
	for g, name := range GroupNames {
		totals[g] = &GroupTotal{Group: g, Name: name}
	}
	for i := range list {
		b := &list[i]
		b.Own = signed(b.NormalSide, b.Debit, b.Credit)
		n, err := net(b.ID, 0)
		if err != nil {
			return nil, nil, err
		}
		b.Rollup = n // net debit
		if b.NormalSide == "credit" {
			b.Rollup = -n
		}
		if t := totals[b.Group]; t != nil {
			t.Accounts++
			t.Total += signed(GroupNormalSide(b.Group), b.Debit, b.Credit)
		}
	}
	out := make([]GroupTotal, 0, len(totals))
	for _, t := range totals {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Group < out[j].Group })
	return list, out, nil
}

// GroupLines sums the posted lines of one group as of a date straight from
// the journal, for reconciling a group total.
func GroupLines(ctx context.Context, q Querier, workspaceID int64, group int, asOf time.Time) (int64, error) {
	day := time.Date(asOf.Year(), asOf.Month(), asOf.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := q.Query(ctx, `
		SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id AND j.posted AND j.entry_date <= $3
		JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
		WHERE l.workspace_id = $1 AND a.account_group = $2`, workspaceID, group, day)
	if err != nil {
		return 0, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("group %d lines: %w", group, err)
	}
	if GroupNormalSide(group) == "credit" {
		v = -v
	}
	return v, nil
}
