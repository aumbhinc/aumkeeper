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

// Books 04 (#576): a receipt or bill recorded once, split across the
// accounts its dollars went to, and posted as one balanced journal.

// Account groups (accounting_accounts.account_group).
const (
	GroupAssets           = 1
	GroupLiabilities      = 2
	GroupEquity           = 3
	GroupRevenue          = 4
	GroupCostOfGoods      = 5
	GroupOperatingExpense = 6
	GroupOtherIncome      = 7
	GroupOtherExpense     = 8
)

// Starter account codes receipts use by default.
const (
	CodeAccountsPayable = "2100"
	CodeInventory       = "1160"
	// CodeRecoverableTax holds the tax on purchases the business claims
	// back (#1538): owed to it, so never part of a cost. 1205 keeps it out
	// of the cash flow's investing range (1210 to 1329).
	CodeRecoverableTax = "1205"
	CodeSalesTax       = "2130"
)

// Split is one part of a receipt: what it bought, in cents.
type Split struct {
	AccountID int64
	Cents     int64
	Memo      string
}

// Receipt is a purchase as printed: its total, how that total splits
// across accounts, and how it was paid. Paid receipts credit
// PaymentAccountID once (checking, cash, a credit card); unpaid bills
// credit accounts payable and are settled later with SettleBill.
type Receipt struct {
	WorkspaceID int64
	// Key identifies the receipt for good: a scanned receipt's ID, or a
	// recurring bill's template and period ("rent:2026-12"). Posting the
	// same key again never posts twice.
	Key              string
	Date             time.Time
	Vendor           string
	TotalCents       int64
	Splits           []Split
	Paid             bool
	PaymentAccountID int64
}

// Errors receipts return, besides Post's.
var (
	ErrAllocationGap  = errors.New("accounting: splits do not add up to the receipt total")
	ErrReceiptAccount = errors.New("accounting: account cannot take this part of a receipt")
	ErrNotApprover    = errors.New("accounting: only an owner or admin of the business can record this")
	ErrNoBill         = errors.New("accounting: no unpaid bill with that key")
)

const maxSplits = 100

// ReceiptLines checks r and builds its journal lines: a debit for each
// split, and one credit for the whole total to the payment account (paid)
// or to payables (unpaid). It does not look accounts up; PostReceipt does.
func ReceiptLines(r Receipt, payable int64) ([]Line, error) {
	if r.TotalCents <= 0 {
		return nil, fmt.Errorf("%w: total must be positive", ErrInvalidJournal)
	}
	if len(r.Splits) == 0 || len(r.Splits) > maxSplits {
		return nil, fmt.Errorf("%w: 1 to %d splits", ErrInvalidJournal, maxSplits)
	}
	var sum big.Int
	lines := make([]Line, 0, len(r.Splits)+1)
	for i, s := range r.Splits {
		if s.AccountID <= 0 || s.Cents <= 0 {
			return nil, fmt.Errorf("%w: split %d needs an account and a positive amount", ErrInvalidJournal, i+1)
		}
		sum.Add(&sum, big.NewInt(s.Cents))
		lines = append(lines, Line{AccountID: s.AccountID, DebitCents: s.Cents})
	}
	if gap := new(big.Int).Sub(big.NewInt(r.TotalCents), &sum); gap.Sign() != 0 {
		return nil, fmt.Errorf("%w: %s cents unallocated", ErrAllocationGap, gap.String())
	}
	credit := payable
	if r.Paid {
		credit = r.PaymentAccountID
	}
	if credit <= 0 {
		return nil, fmt.Errorf("%w: choose how it was paid", ErrInvalidJournal)
	}
	return append(lines, Line{AccountID: credit, CreditCents: r.TotalCents}), nil
}

func receiptSource(key string) string { return "receipt:" + key }
func settleSource(key string) string  { return "bill-paid:" + key }

// approver checks, inside tx, that userID is an owner or admin of the
// workspace, as the ledger page requires.
func approver(ctx context.Context, tx pgx.Tx, workspaceID, userID int64) error {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
		workspaceID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && role != "owner" && role != "admin") {
		return ErrNotApprover
	}
	return err
}

type acct struct {
	group int
	code  string
}

func loadAccount(ctx context.Context, tx pgx.Tx, workspaceID, id int64) (acct, error) {
	var a acct
	err := tx.QueryRow(ctx, `SELECT account_group, code FROM accounting_accounts WHERE workspace_id = $1 AND id = $2 AND active`,
		workspaceID, id).Scan(&a.group, &a.code)
	if errors.Is(err, pgx.ErrNoRows) {
		return acct{}, fmt.Errorf("%w: account %d", ErrAccount, id)
	}
	return a, err
}

func accountByCode(ctx context.Context, tx pgx.Tx, workspaceID int64, code string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = $2 AND active`,
		workspaceID, code).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: no active account %s", ErrAccount, code)
	}
	return id, err
}

// PostReceipt records receipt r, approved by userID, as one journal.
//
// Each split must go to an account a purchase can buy: an asset
// (inventory, equipment), a liability being paid down (loan principal),
// owner draws, cost of goods or an expense, never revenue or other
// income. A paid receipt's payment account must be cash, bank or a credit
// card (an asset or a liability). The same Key with the same splits
// returns the original journal; with different splits it is refused.
func PostReceipt(ctx context.Context, db DB, r Receipt, userID int64) (Posted, error) {
	if strings.TrimSpace(r.Key) == "" || r.Date.IsZero() {
		return Posted{}, fmt.Errorf("%w: receipt key and date", ErrInvalidJournal)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Posted{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, r.WorkspaceID, userID); err != nil {
		return Posted{}, err
	}
	for i, s := range r.Splits {
		if s.AccountID <= 0 {
			continue // ReceiptLines reports it
		}
		a, err := loadAccount(ctx, tx, r.WorkspaceID, s.AccountID)
		if err != nil {
			return Posted{}, err
		}
		if a.group == GroupRevenue || a.group == GroupOtherIncome {
			return Posted{}, fmt.Errorf("%w: split %d goes to income account %s", ErrReceiptAccount, i+1, a.code)
		}
	}
	var payable int64
	if r.Paid {
		a, err := loadAccount(ctx, tx, r.WorkspaceID, r.PaymentAccountID)
		if err != nil {
			return Posted{}, err
		}
		if a.group != GroupAssets && a.group != GroupLiabilities {
			return Posted{}, fmt.Errorf("%w: pay from cash, a bank account or a card, not %s", ErrReceiptAccount, a.code)
		}
	} else if payable, err = accountByCode(ctx, tx, r.WorkspaceID, CodeAccountsPayable); err != nil {
		return Posted{}, err
	}
	lines, err := ReceiptLines(r, payable)
	if err != nil {
		return Posted{}, err
	}
	desc := "Receipt"
	if v := strings.TrimSpace(r.Vendor); v != "" {
		desc += ", " + v
	}
	p, err := PostEntry(ctx, tx, Journal{
		WorkspaceID: r.WorkspaceID, Date: r.Date, SourceKey: receiptSource(r.Key), Description: desc,
		Lines: lines, PostedBy: userID,
	})
	if err != nil {
		return Posted{}, err
	}
	return p, tx.Commit(ctx)
}

// SettleBill pays what is still owed on the unpaid bill posted under key
// from paymentAccountID on date: Dr accounts payable, Cr payment. Earlier
// part payments and vendor credits (PayBills, ApplyVendorCredit) are
// taken off first. The expense was recorded with the bill and is not
// repeated. Settling twice returns the first settlement; a bill with
// nothing left to pay is ErrNothingDue.
func SettleBill(ctx context.Context, db DB, workspaceID int64, key string, paymentAccountID int64, date time.Time, userID int64) (Posted, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return Posted{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return Posted{}, err
	}
	payable, err := accountByCode(ctx, tx, workspaceID, CodeAccountsPayable)
	if err != nil {
		return Posted{}, err
	}
	// The bill's journal row is locked so settlements, part payments and
	// credits of one bill queue up.
	bills, err := lockBills(ctx, tx, workspaceID, payable, []string{key}, date)
	if err != nil {
		return Posted{}, err
	}
	if err := paysFrom(ctx, tx, workspaceID, paymentAccountID, payable); err != nil {
		return Posted{}, err
	}
	b := bills[key]
	owed := b.open
	// Settled before: ask again for what that settlement paid, so the
	// same request replays and a different one is refused.
	existing, err := postedJournal(ctx, tx, workspaceID, settleSource(key))
	if err != nil {
		return Posted{}, err
	}
	if existing != 0 {
		applied, err := allocations(ctx, tx, workspaceID, existing)
		if err != nil {
			return Posted{}, err
		}
		owed = applied[b.id]
	}
	if owed <= 0 {
		return Posted{}, fmt.Errorf("%w: %q", ErrNothingDue, key)
	}
	// Dated before a payment that was reversed later, paying all that is
	// owed now would pay too much at the dates in between.
	if existing == 0 && owed > b.room {
		return Posted{}, fmt.Errorf("%w: %d cents to bill %q, %d owed from %s on", ErrOverpayment, owed, key, b.room, date.Format(time.DateOnly))
	}
	p, err := PostEntry(ctx, tx, Journal{
		WorkspaceID: workspaceID, Date: date, SourceKey: settleSource(key), Description: "Bill paid",
		Lines:    []Line{{AccountID: payable, DebitCents: owed}, {AccountID: paymentAccountID, CreditCents: owed}},
		PostedBy: userID,
	})
	if err != nil {
		return Posted{}, err
	}
	if err := recordAllocations(ctx, tx, workspaceID, p, allocPayment, map[int64]int64{b.id: owed}, key); err != nil {
		return Posted{}, err
	}
	return p, tx.Commit(ctx)
}
