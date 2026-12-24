package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Books 02 (#579): opening balances. What the business owns, what it owes
// to lenders, and what the owners put in are kept apart, previewed as one
// journal that must balance to the cent, and posted once when the owner
// approves.

// OpeningBalance is one account's balance on the opening date, in cents,
// on that account's normal side.
type OpeningBalance struct {
	AccountID int64 `json:"account_id"`
	Cents     int64 `json:"cents"`
	// Detail is the line-level support for the balance: one line per
	// item in stock, customer owing or vendor owed (#586). Inventory,
	// receivables and payables need it; for any account, detail given
	// must add up to Cents exactly.
	Detail []OpeningDetail `json:"detail,omitempty"`
}

// OpeningDetail is one supporting line of an opening balance, in cents.
// Ref names what it is: an item, a customer, a vendor, an invoice.
type OpeningDetail struct {
	Ref   string `json:"ref"`
	Cents int64  `json:"cents"`
}

// OpeningException is one reason the opening balances don't tie out yet.
// The preview lists them all; approval is refused while any remain.
type OpeningException struct {
	AccountID int64
	Code      string
	Name      string
	Kind      string // ExceptionNoDetail, ExceptionDetailDifference or ExceptionPostedBefore
	// BalanceCents is the opening balance entered and DetailCents what its
	// detail adds up to. PostedCents is what journals other than the
	// opening already hold in the account on the opening date, on its
	// normal side. DifferenceCents is what is unexplained.
	BalanceCents, DetailCents, PostedCents, DifferenceCents int64
}

// Opening exception kinds.
const (
	// ExceptionNoDetail: an inventory, receivables or payables balance
	// without line-level detail.
	ExceptionNoDetail = "no-detail"
	// ExceptionDetailDifference: the detail doesn't add up to the balance.
	ExceptionDetailDifference = "detail-difference"
	// ExceptionPostedBefore: the account already has a balance on or
	// before the opening date from other journals, which the opening
	// balances would count a second time.
	ExceptionPostedBefore = "posted-before-opening"
)

// detailRequired are the control accounts whose opening balance must be
// backed by line-level detail: receivables, stock and payables.
var detailRequired = map[string]bool{
	"1150": true, CodeInventory: true, "1170": true, "1180": true, "1190": true,
	CodeAccountsPayable: true,
}

// Limits on opening detail.
const (
	maxOpeningDetail = 10000
	maxOpeningRef    = 200
)

// OpeningUnreconciledError refuses an approval and carries the exception
// report.
type OpeningUnreconciledError struct {
	Exceptions []OpeningException
}

func (e *OpeningUnreconciledError) Error() string {
	return fmt.Sprintf("accounting: %d opening balance exceptions to resolve before approval", len(e.Exceptions))
}

// Is makes errors.Is(err, ErrOpeningUnreconciled) true.
func (e *OpeningUnreconciledError) Is(target error) bool { return target == ErrOpeningUnreconciled }

// Opening is a business's starting position.
type Opening struct {
	Date time.Time `json:"date"`
	// Assets the business owns: cash, bank, inventory, equipment.
	Assets []OpeningBalance `json:"assets"`
	// Liabilities it owes: loans, cards, payables. Never owner money.
	Liabilities []OpeningBalance `json:"liabilities"`
	// Contributions the owners put in. Never loans.
	Contributions []OpeningBalance `json:"contributions"`
}

// OpeningDraft is the stored draft and its preview.
type OpeningDraft struct {
	Opening
	Version   int
	Status    string // draft, posted or cancelled
	JournalID int64
	// Lines is the journal approval would post; Difference is assets
	// minus liabilities minus contributions, and must be 0 to approve.
	Lines      []Line
	Difference int64
	// Exceptions is the exception report of a draft: what keeps the
	// balances from tying out to their detail and to the ledger on the
	// opening date. It must be empty to approve.
	Exceptions []OpeningException
}

// Opening errors.
var (
	ErrOpeningChanged    = errors.New("accounting: the opening balances changed since you looked; review them again")
	ErrOpeningClosed     = errors.New("accounting: the opening balances were already posted or cancelled")
	ErrOpeningDifference = errors.New("accounting: assets don't equal loans plus owner contributions")
	ErrOpeningMapping    = errors.New("accounting: each opening balance needs an active account of the right kind")
	ErrNotOwner          = errors.New("accounting: only the business owner can approve opening balances")
	ErrOpeningDetail     = errors.New("accounting: each detail line needs a name of up to 200 characters and an amount above zero")
	// ErrOpeningUnreconciled: see OpeningUnreconciledError for the report.
	ErrOpeningUnreconciled = errors.New("accounting: the opening balances don't tie out to their detail and the ledger")
)

const openingSource = "opening-balances"

// lines builds the opening journal and the unexplained difference.
func (o Opening) lines() ([]Line, int64, error) {
	var lines []Line
	var diff big.Int
	add := func(list []OpeningBalance, debit bool) error {
		for _, b := range list {
			if b.AccountID <= 0 || b.Cents <= 0 {
				return fmt.Errorf("%w: every balance needs an account and an amount above zero", ErrOpeningMapping)
			}
			if debit {
				lines = append(lines, Line{AccountID: b.AccountID, DebitCents: b.Cents})
				diff.Add(&diff, big.NewInt(b.Cents))
			} else {
				lines = append(lines, Line{AccountID: b.AccountID, CreditCents: b.Cents})
				diff.Sub(&diff, big.NewInt(b.Cents))
			}
		}
		return nil
	}
	if err := add(o.Assets, true); err != nil {
		return nil, 0, err
	}
	if err := add(o.Liabilities, false); err != nil {
		return nil, 0, err
	}
	if err := add(o.Contributions, false); err != nil {
		return nil, 0, err
	}
	if !diff.IsInt64() {
		return nil, 0, fmt.Errorf("%w: amounts too large", ErrInvalidJournal)
	}
	return lines, diff.Int64(), nil
}

// detailTotal checks a balance's detail and returns what it adds up to.
func detailTotal(b OpeningBalance) (int64, error) {
	if len(b.Detail) > maxOpeningDetail {
		return 0, fmt.Errorf("%w: at most %d lines per balance", ErrOpeningDetail, maxOpeningDetail)
	}
	var sum big.Int
	seen := make(map[string]bool, len(b.Detail))
	for _, d := range b.Detail {
		ref := strings.TrimSpace(d.Ref)
		if ref == "" || ref != d.Ref || len(ref) > maxOpeningRef || d.Cents <= 0 {
			return 0, ErrOpeningDetail
		}
		if seen[ref] {
			return 0, fmt.Errorf("%w: %q is listed twice", ErrOpeningDetail, ref)
		}
		seen[ref] = true
		sum.Add(&sum, big.NewInt(d.Cents))
	}
	if !sum.IsInt64() {
		return 0, fmt.Errorf("%w: detail too large", ErrOpeningDetail)
	}
	return sum.Int64(), nil
}

// openingExceptions is the exception report for o: control accounts
// without detail, detail that doesn't add up, and balances already in the
// ledger on or before the opening date from other journals. With none,
// the trial balance on the opening date, once the opening journal posts,
// is exactly the balances entered.
func openingExceptions(ctx context.Context, tx pgx.Tx, workspaceID int64, o Opening) ([]OpeningException, error) {
	var out []OpeningException
	for _, list := range [][]OpeningBalance{o.Assets, o.Liabilities, o.Contributions} {
		for _, b := range list {
			e := OpeningException{AccountID: b.AccountID, BalanceCents: b.Cents}
			err := tx.QueryRow(ctx, `SELECT code, name FROM accounting_accounts WHERE workspace_id = $1 AND id = $2`,
				workspaceID, b.AccountID).Scan(&e.Code, &e.Name)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // a mapping error, refused on its own
			}
			if err != nil {
				return nil, err
			}
			total, err := detailTotal(b)
			if err != nil {
				return nil, err
			}
			e.DetailCents = total
			switch {
			case len(b.Detail) == 0 && detailRequired[e.Code]:
				e.Kind, e.DifferenceCents = ExceptionNoDetail, b.Cents
			case len(b.Detail) > 0 && total != b.Cents:
				e.Kind, e.DifferenceCents = ExceptionDetailDifference, b.Cents-total
			default:
				continue
			}
			out = append(out, e)
		}
	}
	day := time.Date(o.Date.Year(), o.Date.Month(), o.Date.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := tx.Query(ctx, `
		SELECT a.id, a.code, a.name, a.normal_side, SUM(l.debit_cents - l.credit_cents)::bigint
		FROM accounting_lines l
		JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
		JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
		WHERE l.workspace_id = $1 AND j.posted AND j.entry_date <= $2 AND j.source_key <> $3
		GROUP BY a.id, a.code, a.name, a.normal_side
		HAVING SUM(l.debit_cents - l.credit_cents) <> 0
		ORDER BY a.code, a.id`, workspaceID, day, openingSource)
	if err != nil {
		return nil, err
	}
	posted, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (OpeningException, error) {
		var e OpeningException
		var side string
		var net int64
		err := r.Scan(&e.AccountID, &e.Code, &e.Name, &side, &net)
		if side == "credit" {
			net = -net
		}
		e.Kind, e.PostedCents, e.DifferenceCents = ExceptionPostedBefore, net, net
		return e, err
	})
	if err != nil {
		return nil, err
	}
	return append(out, posted...), nil
}

// checkOpeningAccounts makes sure each balance is mapped to an active
// account of this business in the right group: assets to group 1 debit
// accounts, liabilities to group 2, contributions to group 3 credit
// accounts (capital, not draws).
func checkOpeningAccounts(ctx context.Context, tx pgx.Tx, workspaceID int64, o Opening) error {
	check := func(list []OpeningBalance, group int, side string) error {
		for _, b := range list {
			var g int
			var s string
			err := tx.QueryRow(ctx, `SELECT account_group, normal_side FROM accounting_accounts WHERE workspace_id = $1 AND id = $2 AND active`,
				workspaceID, b.AccountID).Scan(&g, &s)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (g != group || s != side)) {
				return fmt.Errorf("%w: account %d", ErrOpeningMapping, b.AccountID)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(o.Assets, GroupAssets, "debit"); err != nil {
		return err
	}
	if err := check(o.Liabilities, GroupLiabilities, "credit"); err != nil {
		return err
	}
	return check(o.Contributions, GroupEquity, "credit")
}

func ownerOnly(ctx context.Context, tx pgx.Tx, workspaceID, userID int64) error {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
		workspaceID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && role != "owner") {
		return ErrNotOwner
	}
	return err
}

func loadOpening(ctx context.Context, tx pgx.Tx, workspaceID int64, lock bool) (OpeningDraft, error) {
	q := `SELECT opening_date, balances, version, status, COALESCE(journal_id, 0) FROM accounting_opening_drafts WHERE workspace_id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	var d OpeningDraft
	var raw []byte
	err := tx.QueryRow(ctx, q, workspaceID).Scan(&d.Date, &raw, &d.Version, &d.Status, &d.JournalID)
	if err != nil {
		return OpeningDraft{}, err
	}
	var o Opening
	if err := json.Unmarshal(raw, &o); err != nil {
		return OpeningDraft{}, err
	}
	d.Assets, d.Liabilities, d.Contributions = o.Assets, o.Liabilities, o.Contributions
	d.Lines, d.Difference, err = d.Opening.lines()
	return d, err
}

// SaveOpening stores the opening balances as a draft for review. version
// is the draft version the person edited (0 for a new draft). It never
// posts: setup interrupted here can be resumed, and nothing is in the
// books until ApproveOpening.
func SaveOpening(ctx context.Context, db DB, workspaceID, userID int64, o Opening, version int) (OpeningDraft, error) {
	if o.Date.IsZero() || o.Date.Year() < minYear {
		return OpeningDraft{}, fmt.Errorf("%w: opening date", ErrInvalidJournal)
	}
	if _, _, err := o.lines(); err != nil {
		return OpeningDraft{}, err
	}
	for _, list := range [][]OpeningBalance{o.Assets, o.Liabilities, o.Contributions} {
		for _, b := range list {
			if _, err := detailTotal(b); err != nil {
				return OpeningDraft{}, err
			}
		}
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return OpeningDraft{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return OpeningDraft{}, err
	}
	if err := checkOpeningAccounts(ctx, tx, workspaceID, o); err != nil {
		return OpeningDraft{}, err
	}
	cur, err := loadOpening(ctx, tx, workspaceID, true)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if version != 0 {
			return OpeningDraft{}, ErrOpeningChanged
		}
	case err != nil:
		return OpeningDraft{}, err
	case cur.Status == "posted":
		return OpeningDraft{}, ErrOpeningClosed
	case cur.Version != version:
		return OpeningDraft{}, ErrOpeningChanged
	}
	raw, err := json.Marshal(Opening{Assets: o.Assets, Liabilities: o.Liabilities, Contributions: o.Contributions})
	if err != nil {
		return OpeningDraft{}, err
	}
	day := time.Date(o.Date.Year(), o.Date.Month(), o.Date.Day(), 0, 0, 0, 0, time.UTC)
	// A cancelled setup can be started again as a fresh draft.
	if _, err := tx.Exec(ctx, `INSERT INTO accounting_opening_drafts (workspace_id, opening_date, balances, updated_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (workspace_id) DO UPDATE SET opening_date = $2, balances = $3, updated_by = $4, updated_at = NOW(),
			version = accounting_opening_drafts.version + 1, status = 'draft'`,
		workspaceID, day, raw, userID); err != nil {
		return OpeningDraft{}, err
	}
	d, err := loadOpening(ctx, tx, workspaceID, false)
	if err != nil {
		return OpeningDraft{}, err
	}
	if d.Exceptions, err = openingExceptions(ctx, tx, workspaceID, d.Opening); err != nil {
		return OpeningDraft{}, err
	}
	return d, tx.Commit(ctx)
}

// PreviewOpening returns the stored draft with the journal it would post
// and, for a draft, its exception report.
func PreviewOpening(ctx context.Context, db DB, workspaceID, userID int64) (OpeningDraft, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return OpeningDraft{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return OpeningDraft{}, err
	}
	d, err := loadOpening(ctx, tx, workspaceID, false)
	if err != nil {
		return OpeningDraft{}, err
	}
	if d.Status == "draft" {
		if d.Exceptions, err = openingExceptions(ctx, tx, workspaceID, d.Opening); err != nil {
			return OpeningDraft{}, err
		}
	}
	return d, tx.Commit(ctx)
}

// ApproveOpening posts the draft at version as the opening journal. Only
// the owner approves. The balances must map to the right accounts,
// balance exactly and have no exceptions (an *OpeningUnreconciledError
// carries the report); approving again returns the posted journal.
func ApproveOpening(ctx context.Context, db DB, workspaceID, ownerID int64, version int) (OpeningDraft, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return OpeningDraft{}, err
	}
	defer tx.Rollback(ctx)
	if err := ownerOnly(ctx, tx, workspaceID, ownerID); err != nil {
		return OpeningDraft{}, err
	}
	d, err := loadOpening(ctx, tx, workspaceID, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return OpeningDraft{}, ErrOpeningChanged
	}
	if err != nil {
		return OpeningDraft{}, err
	}
	switch {
	case d.Status == "posted" && d.Version == version:
		return d, nil // a retried approval
	case d.Status != "draft":
		return OpeningDraft{}, ErrOpeningClosed
	case d.Version != version:
		return OpeningDraft{}, ErrOpeningChanged
	case d.Difference != 0:
		return OpeningDraft{}, fmt.Errorf("%w: %d cents unexplained", ErrOpeningDifference, d.Difference)
	case len(d.Lines) < 2:
		return OpeningDraft{}, fmt.Errorf("%w: nothing to open with", ErrOpeningMapping)
	}
	// Accounts may have been archived since the draft was saved.
	if err := checkOpeningAccounts(ctx, tx, workspaceID, d.Opening); err != nil {
		return OpeningDraft{}, err
	}
	// Sales lock the workspace first. Rows written below point at it, so take
	// it before the period lock, or this and a sale can each wait for the other (#1544).
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return OpeningDraft{}, fmt.Errorf("lock workspace: %w", err)
	}
	// Hold postings for this business while the ledger is compared with
	// the balances, so nothing dated earlier slips in between (#586).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+lockKey+`)`, workspaceID); err != nil {
		return OpeningDraft{}, fmt.Errorf("period lock: %w", err)
	}
	if d.Exceptions, err = openingExceptions(ctx, tx, workspaceID, d.Opening); err != nil {
		return OpeningDraft{}, err
	}
	if len(d.Exceptions) > 0 {
		return OpeningDraft{}, &OpeningUnreconciledError{Exceptions: d.Exceptions}
	}
	p, err := PostEntry(ctx, tx, Journal{WorkspaceID: workspaceID, Date: d.Date, SourceKey: openingSource,
		Description: "Opening balances", Lines: d.Lines, PostedBy: ownerID})
	if err != nil {
		return OpeningDraft{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE accounting_opening_drafts SET status = 'posted', journal_id = $2, updated_by = $3, updated_at = NOW()
		WHERE workspace_id = $1`, workspaceID, p.JournalID, ownerID); err != nil {
		return OpeningDraft{}, err
	}
	d.Status, d.JournalID = "posted", p.JournalID
	return d, tx.Commit(ctx)
}

// CancelOpening drops the draft without posting anything.
func CancelOpening(ctx context.Context, db DB, workspaceID, userID int64, version int) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return err
	}
	d, err := loadOpening(ctx, tx, workspaceID, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOpeningChanged
	}
	if err != nil {
		return err
	}
	switch {
	case d.Status == "cancelled":
		return nil
	case d.Status != "draft":
		return ErrOpeningClosed
	case d.Version != version:
		return ErrOpeningChanged
	}
	if _, err := tx.Exec(ctx, `UPDATE accounting_opening_drafts SET status = 'cancelled', updated_by = $2, updated_at = NOW()
		WHERE workspace_id = $1`, workspaceID, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
