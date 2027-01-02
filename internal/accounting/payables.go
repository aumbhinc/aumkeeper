package accounting

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Books 09 (#580): what is still owed on each unpaid bill, and the vendor
// payments, credits and reversals that change it. A bill is a receipt
// posted unpaid (PostReceipt): its credit to accounts payable is what was
// owed. Every payment or credit records how much of it applies to which
// bill (accounting_bill_allocations), in the same transaction as its
// journal, so the open amounts always add up to what the journals moved
// through accounts payable.

// Errors vendor payments return, besides Post's and the receipt errors.
var (
	ErrBeforeBill = fmt.Errorf("%w: transaction precedes bill", ErrInvalidJournal)
	// ErrOverpayment means more was applied to a bill than is still owed
	// on it. Nothing is posted.
	ErrOverpayment = errors.New("accounting: more than is still owed on the bill")
	// ErrNothingDue means the bill is already paid in full.
	ErrNothingDue = errors.New("accounting: nothing is left to pay on the bill")
	ErrNoPayment  = errors.New("accounting: no vendor payment with that reference")
	// ErrCreditTax means a credit gives back more tax than its bill still
	// holds as recoverable. Nothing is posted.
	ErrCreditTax = errors.New("accounting: more tax than the bill has to give back")
)

// Starter account code early-payment discounts are credited to.
const CodePurchaseDiscounts = "5200"

// Kinds of accounting_bill_allocations rows.
const (
	allocPayment  = "payment"
	allocCredit   = "credit"
	allocReversal = "reversal"
)

// PaymentDate is the day the vendor payment ref was posted on, and false
// when it was not.
func PaymentDate(ctx context.Context, db DB, workspaceID int64, ref string) (time.Time, bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	defer tx.Rollback(ctx)
	id, day, err := postedJournalDate(ctx, tx, workspaceID, paymentSource(ref))
	return day, id != 0, err
}

// CreditDate is the day the vendor credit ref was posted on, and false
// when it was not.
func CreditDate(ctx context.Context, db DB, workspaceID int64, ref string) (time.Time, bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	defer tx.Rollback(ctx)
	id, day, err := postedJournalDate(ctx, tx, workspaceID, creditSource(ref))
	return day, id != 0, err
}

func paymentSource(ref string) string         { return "vendor-payment:" + ref }
func paymentReversalSource(ref string) string { return "vendor-payment-reversal:" + ref }
func creditSource(ref string) string          { return "vendor-credit:" + ref }

// BillAmount is how much of a payment goes to one bill, named by the key
// it was posted under.
type BillAmount struct {
	BillKey string
	Cents   int64
}

// VendorPayment is one payment out of one account, applied to one or more
// unpaid bills. Ref identifies the payment for good (a check number, a
// transfer ID): paying the same Ref again never pays twice.
type VendorPayment struct {
	WorkspaceID      int64
	Ref              string
	Date             time.Time
	PaymentAccountID int64
	Bills            []BillAmount
}

// VendorCredit is a credit from a vendor against one bill: goods sent
// back, an allowance, or an early-payment discount. AccountID is what the
// credit gives back: the inventory or expense account the bill was split
// to, or purchase discounts (CodePurchaseDiscounts).
//
// TaxCents is the part of Cents that is tax on the credit note, given back
// to the recoverable tax account instead of AccountID. It is for a bill
// that posted its tax there, and never more than that bill still holds; a
// bill whose tax was cost is credited whole to AccountID.
//
// Memo is why the credit was given and the vendor's number for it, kept as
// the journal's description in place of Ref. It is not part of what makes
// two credits the same: Ref is.
type VendorCredit struct {
	WorkspaceID int64
	Ref         string
	Date        time.Time
	BillKey     string
	Cents       int64
	AccountID   int64
	TaxCents    int64
	Memo        string
}

// bill is an unpaid bill's journal, locked for this transaction. open is
// what is owed after everything applied to it so far, whatever its date.
// room is the most a new payment or credit dated on lockBills' date can
// take without the bill owing less than nothing at that date or any later
// one: an entry dated before a payment that was reversed later counts at
// the dates in between, when that payment still stood.
type bill struct {
	id   int64
	open int64
	room int64
}

// lockBills locks the journals of the bills posted under keys, in journal
// order so two payments never wait on each other in a circle, and returns
// each with what is still owed on it. A key with no posted journal, or
// whose journal never credited payables (a receipt paid on the spot), is
// ErrNoBill. Nothing can be applied to a bill on a day before the bill's
// own date (on), or the open bills would not add up to payables on the
// days in between.
func lockBills(ctx context.Context, tx pgx.Tx, workspaceID, payable int64, keys []string, on time.Time) (map[string]bill, error) {
	sources := make([]string, len(keys))
	for i, k := range keys {
		sources[i] = receiptSource(k)
	}
	rows, err := tx.Query(ctx, `SELECT id, source_key, entry_date FROM accounting_journals
		WHERE workspace_id = $1 AND source_key = ANY($2) AND posted ORDER BY id FOR UPDATE`, workspaceID, sources)
	if err != nil {
		return nil, err
	}
	type found struct {
		id     int64
		source string
		date   time.Time
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (found, error) {
		var f found
		err := r.Scan(&f.id, &f.source, &f.date)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	bySource := make(map[string]int64, len(list))
	for _, f := range list {
		if on.Format(time.DateOnly) < f.date.Format(time.DateOnly) {
			return nil, fmt.Errorf("%w: dated %s, before its bill of %s", ErrBeforeBill,
				on.Format(time.DateOnly), f.date.Format(time.DateOnly))
		}
		bySource[f.source] = f.id
	}
	bills := make(map[string]bill, len(keys))
	for _, k := range keys {
		id, ok := bySource[receiptSource(k)]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrNoBill, k)
		}
		var billed int64
		err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(credit_cents - debit_cents), 0)::bigint FROM accounting_lines
			WHERE workspace_id = $1 AND journal_id = $2 AND account_id = $3`, workspaceID, id, payable).Scan(&billed)
		if err != nil {
			return nil, err
		}
		if billed <= 0 {
			return nil, fmt.Errorf("%w: %q", ErrNoBill, k)
		}
		applied, peak, err := appliedByDate(ctx, tx, workspaceID, id, on)
		if err != nil {
			return nil, err
		}
		bills[k] = bill{id: id, open: billed - applied, room: billed - peak}
	}
	return bills, nil
}

// appliedByDate returns everything applied to a bill journal, and the most
// that was applied to it as of on or of any later date, counting each
// payment, credit and reversal from its journal's date.
func appliedByDate(ctx context.Context, tx pgx.Tx, workspaceID, billID int64, on time.Time) (applied, peak int64, err error) {
	rows, err := tx.Query(ctx, `SELECT j.entry_date, SUM(a.cents)::bigint FROM accounting_bill_allocations a
		JOIN accounting_journals j ON j.workspace_id = a.workspace_id AND j.id = a.journal_id
		WHERE a.workspace_id = $1 AND a.bill_journal_id = $2
		GROUP BY j.entry_date ORDER BY j.entry_date`, workspaceID, billID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	day := on.Format(time.DateOnly)
	for rows.Next() {
		var d time.Time
		var cents int64
		if err := rows.Scan(&d, &cents); err != nil {
			return 0, 0, err
		}
		applied += cents
		if d.Format(time.DateOnly) <= day || applied > peak {
			peak = applied
		}
	}
	return applied, peak, rows.Err()
}

// postedJournal returns the posted journal of an event, or 0.
func postedJournal(ctx context.Context, tx pgx.Tx, workspaceID int64, source string) (int64, error) {
	id, _, err := postedJournalDate(ctx, tx, workspaceID, source)
	return id, err
}

func postedJournalDate(ctx context.Context, tx pgx.Tx, workspaceID int64, source string) (int64, time.Time, error) {
	var id int64
	var date time.Time
	err := tx.QueryRow(ctx, `SELECT id, entry_date FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted`,
		workspaceID, source).Scan(&id, &date)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	return id, date, err
}

// allocations returns what journal applied to each bill journal.
func allocations(ctx context.Context, tx pgx.Tx, workspaceID, journal int64) (map[int64]int64, error) {
	rows, err := tx.Query(ctx, `SELECT bill_journal_id, cents FROM accounting_bill_allocations
		WHERE workspace_id = $1 AND journal_id = $2`, workspaceID, journal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var billID, cents int64
		if err := rows.Scan(&billID, &cents); err != nil {
			return nil, err
		}
		out[billID] = cents
	}
	return out, rows.Err()
}

func allocate(ctx context.Context, tx pgx.Tx, workspaceID, billID, journal int64, kind string, cents int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO accounting_bill_allocations (workspace_id, bill_journal_id, journal_id, kind, cents)
		VALUES ($1, $2, $3, $4, $5)`, workspaceID, billID, journal, kind, cents)
	return err
}

// paysFrom checks that id is an account a bill can be paid from: cash, a
// bank account or a card (an asset or a liability), not payables itself.
func paysFrom(ctx context.Context, tx pgx.Tx, workspaceID, id, payable int64) error {
	a, err := loadAccount(ctx, tx, workspaceID, id)
	if err != nil {
		return err
	}
	if (a.group != GroupAssets && a.group != GroupLiabilities) || id == payable {
		return fmt.Errorf("%w: pay from cash, a bank account or a card, not %s", ErrReceiptAccount, a.code)
	}
	return nil
}

func validRef(ref string) bool {
	return ref != "" && strings.TrimSpace(ref) == ref
}

// PayBills records vendor payment p, approved by userID, as one journal:
// a debit to accounts payable for each bill's share and one credit to the
// payment account for the whole payment. A share may be part of what is
// owed on a bill; the rest stays open. A share larger than what is still
// owed is ErrOverpayment and nothing posts. No expense or inventory is
// posted: the bill recorded those.
//
// The same Ref with the same shares returns the original journal; with
// different shares, bills or payment account it is ErrReplayConflict.
// Payments and credits against one bill wait for each other, so two
// approvals at once can never pay more than is owed.
func PayBills(ctx context.Context, db DB, p VendorPayment, userID int64) (Posted, error) {
	if !validRef(p.Ref) || p.Date.IsZero() {
		return Posted{}, fmt.Errorf("%w: payment reference and date", ErrInvalidJournal)
	}
	if len(p.Bills) == 0 || len(p.Bills) > maxSplits {
		return Posted{}, fmt.Errorf("%w: 1 to %d bills", ErrInvalidJournal, maxSplits)
	}
	keys := make([]string, len(p.Bills))
	for i, b := range p.Bills {
		if b.BillKey == "" || b.Cents <= 0 {
			return Posted{}, fmt.Errorf("%w: bill %d needs a key and a positive amount", ErrInvalidJournal, i+1)
		}
		if slices.Contains(keys[:i], b.BillKey) {
			return Posted{}, fmt.Errorf("%w: bill %q listed twice", ErrInvalidJournal, b.BillKey)
		}
		keys[i] = b.BillKey
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Posted{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, p.WorkspaceID, userID); err != nil {
		return Posted{}, err
	}
	payable, err := accountByCode(ctx, tx, p.WorkspaceID, CodeAccountsPayable)
	if err != nil {
		return Posted{}, err
	}
	bills, err := lockBills(ctx, tx, p.WorkspaceID, payable, keys, p.Date)
	if err != nil {
		return Posted{}, err
	}
	if err := paysFrom(ctx, tx, p.WorkspaceID, p.PaymentAccountID, payable); err != nil {
		return Posted{}, err
	}
	// A payment already posted under this reference is a replay: what is
	// owed now says nothing about whether it was allowed then.
	existing, err := postedJournal(ctx, tx, p.WorkspaceID, paymentSource(p.Ref))
	if err != nil {
		return Posted{}, err
	}
	lines := make([]Line, 0, len(p.Bills)+1)
	want := make(map[int64]int64, len(p.Bills))
	var total int64
	for _, b := range p.Bills {
		owed := bills[b.BillKey]
		if existing == 0 && b.Cents > owed.room {
			return Posted{}, fmt.Errorf("%w: %d cents to bill %q, %d owed from %s on", ErrOverpayment, b.Cents, b.BillKey, owed.room, p.Date.Format(time.DateOnly))
		}
		if total > total+b.Cents {
			return Posted{}, fmt.Errorf("%w: totals too large", ErrInvalidJournal)
		}
		total += b.Cents
		want[owed.id] = b.Cents
		lines = append(lines, Line{AccountID: payable, DebitCents: b.Cents})
	}
	lines = append(lines, Line{AccountID: p.PaymentAccountID, CreditCents: total})
	posted, err := PostEntry(ctx, tx, Journal{
		WorkspaceID: p.WorkspaceID, Date: p.Date, SourceKey: paymentSource(p.Ref), Description: "Vendor payment " + p.Ref,
		Lines: lines, PostedBy: userID,
	})
	if err != nil {
		return Posted{}, err
	}
	if err := recordAllocations(ctx, tx, p.WorkspaceID, posted, allocPayment, want, p.Ref); err != nil {
		return Posted{}, err
	}
	return posted, tx.Commit(ctx)
}

// recordAllocations writes a new journal's allocations, or, for a replay,
// checks that the journal was applied to the same bills for the same
// amounts: two bills of equal amounts have the same journal lines either
// way round, so the lines alone cannot tell.
func recordAllocations(ctx context.Context, tx pgx.Tx, workspaceID int64, posted Posted, kind string, want map[int64]int64, ref string) error {
	if !posted.Replayed {
		for billID, cents := range want {
			if err := allocate(ctx, tx, workspaceID, billID, posted.JournalID, kind, cents); err != nil {
				return err
			}
		}
		return nil
	}
	got, err := allocations(ctx, tx, workspaceID, posted.JournalID)
	if err != nil {
		return err
	}
	if len(got) != len(want) {
		return fmt.Errorf("%w: %q was applied to other bills", ErrReplayConflict, ref)
	}
	for billID, cents := range want {
		if got[billID] != cents {
			return fmt.Errorf("%w: %q was applied to other bills", ErrReplayConflict, ref)
		}
	}
	return nil
}

// ApplyVendorCredit records vendor credit c, approved by userID, against
// its bill: Dr accounts payable, Cr c.AccountID. The bill's open amount
// drops by the credit and no cash moves. A credit larger than what is
// still owed is ErrOverpayment. The credit may go back to any account a
// receipt can be split to, or to purchase discounts; never to income or
// to payables. The same Ref again returns the original journal.
func ApplyVendorCredit(ctx context.Context, db DB, c VendorCredit, userID int64) (Posted, error) {
	if !validRef(c.Ref) || c.Date.IsZero() || c.BillKey == "" || c.Cents <= 0 || c.TaxCents < 0 || c.TaxCents > c.Cents {
		return Posted{}, fmt.Errorf("%w: credit reference, date, bill and a positive amount", ErrInvalidJournal)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Posted{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, c.WorkspaceID, userID); err != nil {
		return Posted{}, err
	}
	payable, err := accountByCode(ctx, tx, c.WorkspaceID, CodeAccountsPayable)
	if err != nil {
		return Posted{}, err
	}
	bills, err := lockBills(ctx, tx, c.WorkspaceID, payable, []string{c.BillKey}, c.Date)
	if err != nil {
		return Posted{}, err
	}
	a, err := loadAccount(ctx, tx, c.WorkspaceID, c.AccountID)
	if err != nil {
		return Posted{}, err
	}
	if a.group == GroupRevenue || a.group == GroupOtherIncome || c.AccountID == payable || a.code == CodeRecoverableTax {
		return Posted{}, fmt.Errorf("%w: a vendor credit cannot go to %s", ErrReceiptAccount, a.code)
	}
	existing, err := postedJournal(ctx, tx, c.WorkspaceID, creditSource(c.Ref))
	if err != nil {
		return Posted{}, err
	}
	owed := bills[c.BillKey]
	if existing == 0 && c.Cents > owed.room {
		return Posted{}, fmt.Errorf("%w: %d cents credit to bill %q, %d owed from %s on", ErrOverpayment, c.Cents, c.BillKey, owed.room, c.Date.Format(time.DateOnly))
	}
	lines := []Line{{AccountID: payable, DebitCents: c.Cents}}
	if goods := c.Cents - c.TaxCents; goods > 0 {
		lines = append(lines, Line{AccountID: c.AccountID, CreditCents: goods})
	}
	if c.TaxCents > 0 {
		tax, held, err := billTax(ctx, tx, c.WorkspaceID, owed.id)
		if err != nil {
			return Posted{}, err
		}
		if tax == 0 || existing == 0 && c.TaxCents > held {
			return Posted{}, fmt.Errorf("%w: %d cents on bill %q, %d held", ErrCreditTax, c.TaxCents, c.BillKey, held)
		}
		lines = append(lines, Line{AccountID: tax, CreditCents: c.TaxCents})
	}
	desc := "Vendor credit " + c.Ref
	if c.Memo != "" {
		desc = "Vendor credit: " + c.Memo
	}
	posted, err := PostEntry(ctx, tx, Journal{
		WorkspaceID: c.WorkspaceID, Date: c.Date, SourceKey: creditSource(c.Ref), Description: desc,
		Lines:    lines,
		PostedBy: userID,
	})
	if err != nil {
		return Posted{}, err
	}
	if err := recordAllocations(ctx, tx, c.WorkspaceID, posted, allocCredit, map[int64]int64{owed.id: c.Cents}, c.Ref); err != nil {
		return Posted{}, err
	}
	return posted, tx.Commit(ctx)
}

// billTax is the account a bill's recoverable tax went to (0 when it posted
// none) and how much of it no vendor credit has given back.
func billTax(ctx context.Context, tx pgx.Tx, workspaceID, billID int64) (account, held int64, err error) {
	err = tx.QueryRow(ctx, `
		SELECT a.id, COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id AND a.code = $3
		WHERE l.workspace_id = $1 AND (l.journal_id = $2 OR l.journal_id IN (
			SELECT journal_id FROM accounting_bill_allocations
			WHERE workspace_id = $1 AND bill_journal_id = $2 AND kind = 'credit'))
		GROUP BY a.id`, workspaceID, billID, CodeRecoverableTax).Scan(&account, &held)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	return account, held, err
}

// BillTaxHeld is how much recoverable tax each bill still holds: what it
// posted to that account less what vendor credits have given back, the most
// a new credit's TaxCents can be. Bills that hold none are left out.
//
// It only reads; callers authorize the workspace and the user.
func BillTaxHeld(ctx context.Context, q Querier, workspaceID int64, keys []string) (map[string]int64, error) {
	sources := make([]string, len(keys))
	for i, k := range keys {
		sources[i] = receiptSource(k)
	}
	rows, err := q.Query(ctx, `
		SELECT substr(j.source_key, 9), SUM(l.debit_cents - l.credit_cents)::bigint
		FROM accounting_journals j
		JOIN accounting_accounts t ON t.workspace_id = j.workspace_id AND t.code = $3
		JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.account_id = t.id
		     AND (l.journal_id = j.id OR l.journal_id IN (
		          SELECT journal_id FROM accounting_bill_allocations a
		          WHERE a.workspace_id = j.workspace_id AND a.bill_journal_id = j.id AND a.kind = 'credit'))
		WHERE j.workspace_id = $1 AND j.source_key = ANY($2) AND j.posted
		GROUP BY j.id, j.source_key
		HAVING SUM(l.debit_cents - l.credit_cents) > 0`, workspaceID, sources, CodeRecoverableTax)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var key string
		var cents int64
		if err := rows.Scan(&key, &cents); err != nil {
			return nil, err
		}
		out[key] = cents
	}
	return out, rows.Err()
}

// ReverseVendorPayment undoes the payment posted under ref (a bounced
// check, a payment keyed to the wrong bills) with a linked journal dated
// date (not before the payment): every line of the payment the other way
// round. Each bill owes again what the payment had applied to it. The
// original journal stands, and its Ref stays used: pay again under a new
// reference. Reversing again on the same date returns the first reversal.
func ReverseVendorPayment(ctx context.Context, db DB, workspaceID int64, ref string, date time.Time, userID int64) (Posted, error) {
	if !validRef(ref) || date.IsZero() {
		return Posted{}, fmt.Errorf("%w: payment reference and date", ErrInvalidJournal)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Posted{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return Posted{}, err
	}
	payment, paidOn, err := postedJournalDate(ctx, tx, workspaceID, paymentSource(ref))
	if err != nil {
		return Posted{}, err
	}
	if payment == 0 {
		return Posted{}, fmt.Errorf("%w: %q", ErrNoPayment, ref)
	}
	if date.Format(time.DateOnly) < paidOn.Format(time.DateOnly) {
		return Posted{}, fmt.Errorf("%w: reversal dated before the payment", ErrInvalidJournal)
	}
	applied, err := allocations(ctx, tx, workspaceID, payment)
	if err != nil {
		return Posted{}, err
	}
	// The same lock, in the same order, that payments and credits take.
	billIDs := make([]int64, 0, len(applied))
	for id := range applied {
		billIDs = append(billIDs, id)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM (SELECT id FROM accounting_journals
		WHERE workspace_id = $1 AND id = ANY($2) ORDER BY id FOR UPDATE) locked`, workspaceID, billIDs); err != nil {
		return Posted{}, err
	}
	rows, err := tx.Query(ctx, `SELECT account_id, credit_cents, debit_cents FROM accounting_lines
		WHERE workspace_id = $1 AND journal_id = $2 ORDER BY id`, workspaceID, payment)
	if err != nil {
		return Posted{}, err
	}
	lines, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Line, error) {
		var l Line
		err := r.Scan(&l.AccountID, &l.DebitCents, &l.CreditCents)
		return l, err
	})
	if err != nil {
		return Posted{}, err
	}
	posted, err := PostEntry(ctx, tx, Journal{
		WorkspaceID: workspaceID, Date: date, SourceKey: paymentReversalSource(ref), Description: "Vendor payment " + ref + " reversed",
		Lines: lines, PostedBy: userID, Reverses: payment,
	})
	if err != nil {
		return Posted{}, err
	}
	if !posted.Replayed {
		for billID, cents := range applied {
			if err := allocate(ctx, tx, workspaceID, billID, posted.JournalID, allocReversal, -cents); err != nil {
				return Posted{}, err
			}
		}
	}
	return posted, tx.Commit(ctx)
}

// OpenBill is a bill with something still owed on it as of a date.
type OpenBill struct {
	Key         string
	Date        time.Time
	Description string
	// BilledCents is the bill's credit to accounts payable. PaidCents is
	// payments less reversals, CreditCents is vendor credits, and
	// OpenCents is what is left: billed minus paid minus credits.
	BilledCents int64
	PaidCents   int64
	CreditCents int64
	OpenCents   int64
}

// OpenBills returns the business's bills that still have an amount owed
// as of asOf, oldest first, counting only bills, payments, credits and
// reversals dated on or before it. Their OpenCents add up to what those
// journals left in accounts payable at the same date, so the list
// reconciles to the control account whenever everything in payables came
// through a bill.
//
// It only reads; callers authorize the workspace and the user.
func OpenBills(ctx context.Context, q Querier, workspaceID int64, asOf time.Time) ([]OpenBill, error) {
	day := time.Date(asOf.Year(), asOf.Month(), asOf.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := q.Query(ctx, `
		SELECT substr(j.source_key, 9), j.entry_date, j.description, b.billed, x.paid, x.credited
		FROM accounting_journals j
		JOIN accounting_accounts p ON p.workspace_id = j.workspace_id AND p.code = $3
		JOIN LATERAL (
			SELECT COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint AS billed
			FROM accounting_lines l
			WHERE l.workspace_id = j.workspace_id AND l.journal_id = j.id AND l.account_id = p.id) b ON true
		JOIN LATERAL (
			SELECT COALESCE(SUM(a.cents) FILTER (WHERE a.kind <> 'credit'), 0)::bigint AS paid,
			       COALESCE(SUM(a.cents) FILTER (WHERE a.kind = 'credit'), 0)::bigint AS credited
			FROM accounting_bill_allocations a
			JOIN accounting_journals aj ON aj.workspace_id = a.workspace_id AND aj.id = a.journal_id
			     AND aj.posted AND aj.entry_date <= $2
			WHERE a.workspace_id = j.workspace_id AND a.bill_journal_id = j.id) x ON true
		WHERE j.workspace_id = $1 AND j.posted AND j.entry_date <= $2
		  AND left(j.source_key, 8) = 'receipt:' AND b.billed > 0 AND b.billed - x.paid - x.credited <> 0
		ORDER BY j.entry_date, j.id`, workspaceID, day, CodeAccountsPayable)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OpenBill, error) {
		var b OpenBill
		err := r.Scan(&b.Key, &b.Date, &b.Description, &b.BilledCents, &b.PaidCents, &b.CreditCents)
		b.OpenCents = b.BilledCents - b.PaidCents - b.CreditCents
		return b, err
	})
}
