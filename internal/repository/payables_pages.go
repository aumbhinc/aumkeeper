package repository

// What the payables pages read and record (#1732), on top of the books'
// open bills, payments and credits (internal/accounting/payables.go): what
// is owed to each supplier and how old it is, one supplier's statement, one
// payment across several of a supplier's bills, and a supplier's credit
// against one bill. A bill in accounts payable belongs to a supplier through
// purchase_order_bills; one that isn't there has no supplier on record.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors the payables pages return, besides those of paying one bill.
var (
	ErrPayNoBills       = errors.New("choose at least one bill to pay")
	ErrPayTooManyBills  = errors.New("too many bills for one payment")
	ErrBillNotSuppliers = errors.New("a bill is not one of this supplier's")
	ErrPayablesAccount  = errors.New("an account in the books this needs is archived")
	ErrCreditAmount     = errors.New("credit amount is out of range")
	ErrCreditReason     = errors.New("choose why the supplier gave the credit")
	ErrCreditNumber     = errors.New("a credit needs the supplier's credit note number")
	ErrCreditText       = errors.New("the credit note number or note is too long")
	ErrCreditAccount    = errors.New("the books' purchase discounts account is archived, or its code is used for something else")
	ErrCreditTaxMissing = errors.New("say how much of the credit is tax: this bill's tax was claimed back")
	ErrCreditTaxAmount  = errors.New("the tax in a credit is from zero to the credit, and no more than the bill still holds")
	ErrCreditOverOwed   = errors.New("the credit is more than is still owed on the bill")
	ErrCreditKeyUsed    = errors.New("credit form key was used for another credit")
)

// maxPayBills is how many bills one payment can cover, the books' own limit.
const maxPayBills = 100

// PayablesBuckets is an amount owed split by the age of its bills: 0 to 30
// days, 31 to 60, 61 to 90, and over 90.
type PayablesBuckets [4]int64

// payablesBucket is where a bill that many days old goes.
func payablesBucket(days int) int {
	switch {
	case days <= 30:
		return 0
	case days <= 60:
		return 1
	case days <= 90:
		return 2
	}
	return 3
}

// PayablesBill is a bill with something still owed on it.
type PayablesBill struct {
	accounting.OpenBill
	// ID, POID, POLabel and InvoiceRef are zero for a bill with no supplier
	// on record.
	ID         int64
	POID       int64
	POLabel    string
	InvoiceRef string
	Days       int // from the bill's date to the report's
	Bucket     int
	// TaxHeldCents is recoverable tax the bill posted and no credit has
	// given back. A credit against the bill says how much of it is tax.
	TaxHeldCents int64
}

// PayablesSupplier is what is owed to one supplier. ID is 0 for the bills
// with no supplier on record.
type PayablesSupplier struct {
	ID       int64
	Name     string
	Archived bool
	Bills    []PayablesBill
	Buckets  PayablesBuckets
	Total    int64
}

// PayablesReport is what is owed as of a date.
type PayablesReport struct {
	AsOf      time.Time
	Suppliers []PayablesSupplier // by name; no supplier on record is last
	Buckets   PayablesBuckets
	Total     int64
	// BooksCents is the balance of accounts payable from every posted
	// journal line dated on or before AsOf. It differs from Total when
	// something reached accounts payable without a bill.
	BooksCents int64
}

// inSnapshot runs fn on one unchanging view of the database, so figures read
// one after another agree with each other.
func inSnapshot(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Payables is everything still owed as of a date, by supplier and age, with
// the balance of accounts payable at the same date beside it.
func Payables(ctx context.Context, pool *pgxpool.Pool, ws int, asOf time.Time) (PayablesReport, error) {
	r := PayablesReport{AsOf: dateOnly(asOf)}
	err := inSnapshot(ctx, pool, func(tx pgx.Tx) error {
		open, err := accounting.OpenBills(ctx, tx, int64(ws), r.AsOf)
		if err != nil {
			return fmt.Errorf("read open bills: %w", err)
		}
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint
			FROM accounting_lines l
			JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id AND a.code = $2
			JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
			WHERE l.workspace_id = $1 AND j.posted AND j.entry_date <= $3`,
			ws, accounting.CodeAccountsPayable, r.AsOf).Scan(&r.BooksCents); err != nil {
			return fmt.Errorf("read accounts payable: %w", err)
		}
		keys := make([]string, len(open))
		for i, b := range open {
			keys[i] = b.Key
		}
		held, err := accounting.BillTaxHeld(ctx, tx, int64(ws), keys)
		if err != nil {
			return fmt.Errorf("read tax on bills: %w", err)
		}
		type owner struct {
			bill       PayablesBill
			supplierID int64
			name       string
			archived   bool
		}
		owners := map[string]owner{}
		rows, err := tx.Query(ctx, `
			SELECT b.bill_key, b.id, b.po_id, o.number, b.invoice_ref, s.id, s.name, s.archived_at IS NOT NULL
			FROM purchase_order_bills b
			JOIN purchase_orders o ON o.workspace_id = b.workspace_id AND o.id = b.po_id
			JOIN suppliers s ON s.workspace_id = b.workspace_id AND s.id = b.supplier_id
			WHERE b.workspace_id = $1 AND b.bill_key = ANY($2)`, ws, keys)
		if err != nil {
			return fmt.Errorf("read suppliers of bills: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var o owner
			var key string
			var number int
			if err := rows.Scan(&key, &o.bill.ID, &o.bill.POID, &number, &o.bill.InvoiceRef, &o.supplierID, &o.name, &o.archived); err != nil {
				return fmt.Errorf("read supplier of bill: %w", err)
			}
			o.bill.POLabel = PurchaseOrder{Number: number}.Label()
			owners[key] = o
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read suppliers of bills: %w", err)
		}
		at := map[int64]int{}
		for _, ob := range open {
			o := owners[ob.Key]
			b := o.bill
			b.OpenBill, b.TaxHeldCents = ob, held[ob.Key]
			b.Days = int(r.AsOf.Sub(dateOnly(ob.Date)).Hours() / 24)
			b.Bucket = payablesBucket(b.Days)
			i, ok := at[o.supplierID]
			if !ok {
				i = len(r.Suppliers)
				at[o.supplierID] = i
				r.Suppliers = append(r.Suppliers, PayablesSupplier{ID: o.supplierID, Name: o.name, Archived: o.archived})
			}
			s := &r.Suppliers[i]
			s.Bills = append(s.Bills, b)
			s.Buckets[b.Bucket] += b.OpenCents
			s.Total += b.OpenCents
			r.Buckets[b.Bucket] += b.OpenCents
			r.Total += b.OpenCents
		}
		return nil
	})
	if err != nil {
		return PayablesReport{}, err
	}
	slices.SortStableFunc(r.Suppliers, func(a, b PayablesSupplier) int {
		if (a.ID == 0) != (b.ID == 0) {
			if a.ID == 0 {
				return 1
			}
			return -1
		}
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return int(min(max(a.ID-b.ID, -1), 1))
	})
	return r, nil
}

// Kinds of supplier statement lines.
const (
	SupplierLineBill     = "bill"
	SupplierLinePayment  = "payment"
	SupplierLineCredit   = "credit"
	SupplierLineReversal = "reversal"
)

// SupplierStatementLine is one bill, payment, credit or reversal. Cents is
// positive when it raises what is owed.
type SupplierStatementLine struct {
	Date time.Time
	Kind string
	// Bills names the bills it is or was applied to: "invoice INV-7", or
	// the order when the bill has no invoice number.
	Bills []string
	// Detail is the account a payment came from, or what the books say
	// about a credit.
	Detail  string
	Cents   int64
	Balance int64
}

// SupplierStatementReport is a supplier's account between two dates.
// Closing is what is owed at To, by the same rule as Payables.
type SupplierStatementReport struct {
	Supplier                         Supplier
	From, To                         time.Time
	Opening, Closing                 int64
	Billed, Paid, Credited, Reversed int64 // within the dates, all positive
	Lines                            []SupplierStatementLine
}

// SupplierStatement lists what changed what is owed to a supplier from from
// to to, both included, oldest first. A supplier of another business is
// ErrNotFound.
func SupplierStatement(ctx context.Context, pool *pgxpool.Pool, ws int, supplierID int64, from, to time.Time) (SupplierStatementReport, error) {
	st := SupplierStatementReport{From: dateOnly(from), To: dateOnly(to)}
	err := inSnapshot(ctx, pool, func(tx pgx.Tx) error {
		s := &st.Supplier
		err := tx.QueryRow(ctx, `
			SELECT id, name, contact_name, email, phone, terms, lead_time_days, notes, archived_at IS NOT NULL, created_at
			FROM suppliers WHERE workspace_id = $1 AND id = $2`, ws, supplierID).
			Scan(&s.ID, &s.Name, &s.ContactName, &s.Email, &s.Phone, &s.Terms, &s.LeadTimeDays, &s.Notes, &s.Archived, &s.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read supplier: %w", err)
		}
		// Each bill's credit to accounts payable, and everything applied to
		// it, on the date of its journal: the rows OpenBills adds up. A
		// payment across several bills is one line.
		rows, err := tx.Query(ctx, `
			WITH bills AS (
				SELECT j.id, j.entry_date, x.billed,
				       CASE WHEN btrim(b.invoice_ref) <> '' THEN 'invoice ' || b.invoice_ref
				            ELSE 'PO-' || lpad(o.number::text, greatest(4, length(o.number::text)), '0') END AS label
				FROM purchase_order_bills b
				JOIN purchase_orders o ON o.workspace_id = b.workspace_id AND o.id = b.po_id
				JOIN accounting_journals j ON j.workspace_id = b.workspace_id AND j.source_key = 'receipt:' || b.bill_key AND j.posted
				JOIN accounting_accounts p ON p.workspace_id = b.workspace_id AND p.code = $3
				JOIN LATERAL (
					SELECT COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint AS billed FROM accounting_lines l
					WHERE l.workspace_id = b.workspace_id AND l.journal_id = j.id AND l.account_id = p.id) x ON x.billed > 0
				WHERE b.workspace_id = $1 AND b.supplier_id = $2
			), entries AS (
				SELECT id AS journal_id, entry_date, 'bill' AS kind, billed AS cents, ARRAY[label] AS labels FROM bills
				UNION ALL
				SELECT aj.id, aj.entry_date, a.kind, -SUM(a.cents)::bigint, array_agg(bills.label ORDER BY bills.id)
				FROM accounting_bill_allocations a
				JOIN bills ON bills.id = a.bill_journal_id
				JOIN accounting_journals aj ON aj.workspace_id = a.workspace_id AND aj.id = a.journal_id AND aj.posted
				WHERE a.workspace_id = $1
				GROUP BY aj.id, aj.entry_date, a.kind
			)
			SELECT e.entry_date, e.kind, e.cents, e.labels,
			       CASE e.kind
			            WHEN 'credit' THEN j.description
			            WHEN 'payment' THEN COALESCE((
			                 SELECT string_agg(ac.name, ', ' ORDER BY ac.code) FROM accounting_lines l
			                 JOIN accounting_accounts ac ON ac.workspace_id = l.workspace_id AND ac.id = l.account_id
			                 WHERE l.workspace_id = $1 AND l.journal_id = e.journal_id AND l.credit_cents > 0), '')
			            ELSE '' END
			FROM entries e
			JOIN accounting_journals j ON j.workspace_id = $1 AND j.id = e.journal_id
			WHERE e.entry_date <= $4
			ORDER BY e.entry_date, e.journal_id`, ws, supplierID, accounting.CodeAccountsPayable, st.To)
		if err != nil {
			return fmt.Errorf("read statement: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var l SupplierStatementLine
			if err := rows.Scan(&l.Date, &l.Kind, &l.Cents, &l.Bills, &l.Detail); err != nil {
				return fmt.Errorf("read statement line: %w", err)
			}
			st.Closing += l.Cents
			if l.Date.Before(st.From) {
				st.Opening += l.Cents
				continue
			}
			switch l.Kind {
			case SupplierLineBill:
				st.Billed += l.Cents
			case SupplierLinePayment:
				st.Paid -= l.Cents
			case SupplierLineCredit:
				st.Credited -= l.Cents
			case SupplierLineReversal:
				st.Reversed += l.Cents
			}
			l.Balance = st.Closing
			st.Lines = append(st.Lines, l)
		}
		return rows.Err()
	})
	if err != nil {
		return SupplierStatementReport{}, err
	}
	return st, nil
}

// SupplierBillShare is how much of a payment goes to one bill, named by its
// purchase_order_bills ID.
type SupplierBillShare struct {
	BillID int64
	Cents  int64
}

// SupplierPaymentInput is one payment to one supplier across its bills. Key
// is the form's one-time key: the same payment sent twice pays once. It is
// dated the business's day, or, when Key already paid, the day it paid on:
// a form sent again after midnight is the same payment (#1354).
type SupplierPaymentInput struct {
	SupplierID int64
	Bills      []SupplierBillShare
	AccountID  int64
	Key        string
	Now        time.Time // the clock; zero means time.Now()
}

// PaySupplier records one payment across several bills of one supplier: one
// journal, each bill reduced by its share. Owners and admins only. If any
// share is more than is still owed on its bill, or any bill is not that
// supplier's in this business, nothing is recorded.
func PaySupplier(ctx context.Context, pool *pgxpool.Pool, ws int, in SupplierPaymentInput, by domain.User) (SupplierPayResult, error) {
	switch {
	case !validReceiptKey(in.Key):
		return SupplierPayResult{}, ErrPOKey
	case len(in.Bills) == 0:
		return SupplierPayResult{}, ErrPayNoBills
	case len(in.Bills) > maxPayBills:
		return SupplierPayResult{}, ErrPayTooManyBills
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return SupplierPayResult{}, err
	}
	var one int
	err := pool.QueryRow(ctx, `SELECT 1 FROM suppliers WHERE workspace_id = $1 AND id = $2`, ws, in.SupplierID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupplierPayResult{}, ErrNotFound
	}
	if err != nil {
		return SupplierPayResult{}, fmt.Errorf("read supplier: %w", err)
	}
	shares := make([]accounting.BillAmount, 0, len(in.Bills))
	seen := map[int64]bool{}
	for _, b := range in.Bills {
		if b.Cents <= 0 || b.Cents > maxCents {
			return SupplierPayResult{}, ErrPayAmount
		}
		var key string
		err := pool.QueryRow(ctx, `SELECT bill_key FROM purchase_order_bills WHERE workspace_id = $1 AND supplier_id = $2 AND id = $3`,
			ws, in.SupplierID, b.BillID).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && seen[b.BillID] {
			return SupplierPayResult{}, ErrBillNotSuppliers
		}
		if err != nil {
			return SupplierPayResult{}, fmt.Errorf("read bill: %w", err)
		}
		seen[b.BillID] = true
		shares = append(shares, accounting.BillAmount{BillKey: key, Cents: b.Cents})
	}
	var allowed bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM accounting_accounts
		WHERE workspace_id = $1 AND id = $2 AND code = ANY($3) AND active AND archived_at IS NULL)`,
		ws, in.AccountID, PayFromCodes).Scan(&allowed); err != nil {
		return SupplierPayResult{}, fmt.Errorf("read pay account: %w", err)
	}
	if !allowed {
		return SupplierPayResult{}, ErrPayAccount
	}
	// The same reference a payment from an order's page has, so one form key
	// is one payment wherever it was sent.
	ref := "po-pay-" + in.Key
	posted, err := onceOnItsDay(ctx, pool, ws, in.Now,
		func() (time.Time, bool, error) { return accounting.PaymentDate(ctx, pool, int64(ws), ref) },
		func(day time.Time) (accounting.Posted, error) {
			return accounting.PayBills(ctx, pool, accounting.VendorPayment{
				WorkspaceID: int64(ws), Ref: ref, Date: day, PaymentAccountID: in.AccountID, Bills: shares,
			}, int64(by.ID))
		})
	switch {
	case errors.Is(err, accounting.ErrOverpayment):
		return SupplierPayResult{}, ErrPayMoreThanOwed
	case errors.Is(err, accounting.ErrBeforeBill):
		return SupplierPayResult{}, ErrBeforeBill
	case errors.Is(err, accounting.ErrPeriodClosed):
		return SupplierPayResult{}, ErrPayPeriodClosed
	case errors.Is(err, accounting.ErrReplayConflict):
		return SupplierPayResult{}, ErrPayKeyUsed
	case errors.Is(err, accounting.ErrNotApprover):
		return SupplierPayResult{}, ErrNotManager
	case errors.Is(err, accounting.ErrAccount):
		return SupplierPayResult{}, ErrPayablesAccount
	case err != nil:
		return SupplierPayResult{}, fmt.Errorf("pay supplier: %w", err)
	}
	return SupplierPayResult{JournalID: posted.JournalID, Duplicate: posted.Replayed}, nil
}

// onceOnItsDay posts on the business's day, or on the day the same event
// was already posted (first), as PaySupplierBill does (#1354): the date is
// part of what makes two postings the same.
func onceOnItsDay(ctx context.Context, q StorefrontQueryer, ws int, now time.Time,
	first func() (time.Time, bool, error), post func(day time.Time) (accounting.Posted, error)) (accounting.Posted, error) {
	day, found, err := first()
	if err == nil && !found {
		day, err = businessDay(ctx, q, ws, now)
	}
	if err != nil {
		return accounting.Posted{}, err
	}
	day = dateOnly(day)
	posted, err := post(day)
	if errors.Is(err, accounting.ErrReplayConflict) {
		// Both were sent at once, one on each side of midnight.
		if was, found, dateErr := first(); dateErr == nil && found && !dateOnly(was).Equal(day) {
			return post(dateOnly(was))
		}
	}
	return posted, err
}

// SupplierCreditReasons are the reasons a credit can be recorded for, with
// how the books and the pages say them. Returned and damaged goods are not
// here: they also move stock and its cost.
var SupplierCreditReasons = []struct{ Code, Label string }{
	{"price_correction", "Price correction"},
	{"discount", "Discount"},
	{"allowance", "Allowance"},
}

// SupplierCreditInput is a supplier's credit against one bill. TaxCents is
// the tax in it as the credit note shows it, nil when it was not given;
// a bill that still holds claimed-back tax needs an answer, even if zero.
// Key and Now are as in SupplierPaymentInput.
type SupplierCreditInput struct {
	BillID   int64
	Cents    int64
	TaxCents *int64
	Reason   string
	Number   string
	Note     string
	Key      string
	Now      time.Time
}

// RecordSupplierCredit lowers what is owed on one bill by a supplier's
// credit: debit accounts payable, credit purchase discounts, and give back
// the tax in it that the bill claimed. No money and no stock moves. Owners
// and admins only. A bill of another business is ErrNotFound.
func RecordSupplierCredit(ctx context.Context, pool *pgxpool.Pool, ws int, in SupplierCreditInput, by domain.User) (SupplierPayResult, error) {
	in.Number = strings.Join(strings.Fields(in.Number), " ")
	in.Note = strings.Join(strings.Fields(in.Note), " ")
	memo := ""
	for _, r := range SupplierCreditReasons {
		if r.Code == in.Reason {
			memo = strings.ToLower(r.Label) + ", credit note " + in.Number
		}
	}
	switch {
	case !validReceiptKey(in.Key):
		return SupplierPayResult{}, ErrPOKey
	case in.Cents <= 0 || in.Cents > maxCents:
		return SupplierPayResult{}, ErrCreditAmount
	case in.TaxCents != nil && (*in.TaxCents < 0 || *in.TaxCents > in.Cents):
		return SupplierPayResult{}, ErrCreditTaxAmount
	case memo == "":
		return SupplierPayResult{}, ErrCreditReason
	case in.Number == "":
		return SupplierPayResult{}, ErrCreditNumber
	case utf8.RuneCountInString(in.Number) > 80 || utf8.RuneCountInString(in.Note) > 200:
		return SupplierPayResult{}, ErrCreditText
	}
	if in.Note != "" {
		memo += ". " + in.Note
	}
	// One transaction, so a refused credit leaves nothing behind, not even
	// the purchase discounts account it would have opened.
	tx, err := pool.Begin(ctx)
	if err != nil {
		return SupplierPayResult{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := requireManager(ctx, tx, ws, by.ID); err != nil {
		return SupplierPayResult{}, err
	}
	var billKey string
	err = tx.QueryRow(ctx, `SELECT bill_key FROM purchase_order_bills WHERE workspace_id = $1 AND id = $2`, ws, in.BillID).Scan(&billKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupplierPayResult{}, ErrNotFound
	}
	if err != nil {
		return SupplierPayResult{}, fmt.Errorf("read bill: %w", err)
	}
	var tax int64
	if in.TaxCents != nil {
		tax = *in.TaxCents
	} else {
		held, err := accounting.BillTaxHeld(ctx, tx, int64(ws), []string{billKey})
		if err != nil {
			return SupplierPayResult{}, fmt.Errorf("read tax on bill: %w", err)
		}
		if held[billKey] > 0 {
			return SupplierPayResult{}, ErrCreditTaxMissing
		}
	}
	// Most businesses have never posted to purchase discounts: the account
	// is created from the starter chart. One that was archived, or whose
	// code the business uses for something else, is not touched.
	ids, err := resolveLedgerAccounts(ctx, tx, ws, starterAccounts(accounting.CodePurchaseDiscounts))
	if errors.Is(err, pgx.ErrNoRows) {
		return SupplierPayResult{}, ErrCreditAccount
	}
	if err != nil {
		return SupplierPayResult{}, err
	}
	ref := "po-credit-" + in.Key
	posted, err := onceOnItsDay(ctx, tx, ws, in.Now,
		func() (time.Time, bool, error) { return accounting.CreditDate(ctx, tx, int64(ws), ref) },
		func(day time.Time) (accounting.Posted, error) {
			return accounting.ApplyVendorCredit(ctx, tx, accounting.VendorCredit{
				WorkspaceID: int64(ws), Ref: ref, Date: day, BillKey: billKey, Cents: in.Cents,
				AccountID: ids[accounting.CodePurchaseDiscounts], TaxCents: tax, Memo: memo,
			}, int64(by.ID))
		})
	switch {
	case errors.Is(err, accounting.ErrOverpayment):
		return SupplierPayResult{}, ErrCreditOverOwed
	case errors.Is(err, accounting.ErrCreditTax):
		return SupplierPayResult{}, ErrCreditTaxAmount
	case errors.Is(err, accounting.ErrBeforeBill):
		return SupplierPayResult{}, ErrBeforeBill
	case errors.Is(err, accounting.ErrPeriodClosed):
		return SupplierPayResult{}, ErrPayPeriodClosed
	case errors.Is(err, accounting.ErrReplayConflict):
		return SupplierPayResult{}, ErrCreditKeyUsed
	case errors.Is(err, accounting.ErrNotApprover):
		return SupplierPayResult{}, ErrNotManager
	case errors.Is(err, accounting.ErrAccount):
		return SupplierPayResult{}, ErrPayablesAccount
	case err != nil:
		return SupplierPayResult{}, fmt.Errorf("record credit: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SupplierPayResult{}, fmt.Errorf("commit: %w", err)
	}
	return SupplierPayResult{JournalID: posted.JournalID, Duplicate: posted.Replayed}, nil
}
