package repository

// Reads and the one write the purchasing pages need on top of
// purchase_orders.go (#538): the products an order can name, the bills on
// an order with what is still owed on each, the accounts a supplier can be
// paid from, and paying one bill of an order.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors paying a supplier bill returns.
var (
	ErrPayAmount         = errors.New("payment amount is out of range")
	ErrPayAccount        = errors.New("pay from cash on hand, checking, savings, petty cash or a credit card")
	ErrPayMoreThanOwed   = errors.New("the payment is more than is still owed on the bill")
	ErrPayPeriodClosed   = errors.New("the books are closed for that date")
	ErrPayKeyUsed        = errors.New("payment form key was used for another payment")
	ErrBillNotOnPurchase = errors.New("that bill is not on this order")
)

// PayFromCodes are the accounts a supplier can be paid from, in the order
// the form lists them: cash on hand, checking, savings, petty cash and
// credit cards payable.
var PayFromCodes = []string{"1100", "1110", "1120", "1130", "2110"}

// PurchasableProduct is an active product an order line can name.
type PurchasableProduct struct {
	ID        int
	SKU       string
	Name      string
	Stock     int
	CostCents int64
}

// MaxPurchasable is how many products the order form can list.
const MaxPurchasable = 2000

// ProductByCode finds the product a SKU or barcode belongs to. pack is true
// for the code of a pack of it. ErrNotFound when it is nobody's.
func ProductByCode(ctx context.Context, q poReader, ws int, code string) (id int, pack bool, err error) {
	o, ok, err := lookupCode(ctx, q, ws, code)
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 0, false, ErrNotFound
	}
	return o.ProductID, o.PackID != 0, nil
}

// PurchasableProducts lists the business's active products by name; one more
// than MaxPurchasable when there are more than that.
func PurchasableProducts(ctx context.Context, q poReader, ws int) ([]PurchasableProduct, error) {
	rows, err := q.Query(ctx, `
		SELECT id, sku, name, stock_quantity, round(cost * 100)::bigint
		FROM products WHERE workspace_id = $1 AND status = $2
		ORDER BY lower(name), id LIMIT $3`, ws, domain.ProductStatusActive, MaxPurchasable+1)
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	defer rows.Close()
	var out []PurchasableProduct
	for rows.Next() {
		var p PurchasableProduct
		if err := rows.Scan(&p.ID, &p.SKU, &p.Name, &p.Stock, &p.CostCents); err != nil {
			return nil, fmt.Errorf("read product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// OrderBill is a bill on an order with what the books say is still owed.
type OrderBill struct {
	POBill
	PaidCents   int64 // paid less reversals
	CreditCents int64
	OwedCents   int64
}

// OrderBills lists the bills recorded on one order, oldest first, with
// what is still owed on each from the books' open bills.
func OrderBills(ctx context.Context, q poReader, ws int, poID int64) ([]OrderBill, error) {
	rows, err := q.Query(ctx, `
		SELECT id, po_id, bill_key, invoice_ref, cents, billed_on, ahead_cents
		FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2 ORDER BY id`, ws, poID)
	if err != nil {
		return nil, fmt.Errorf("list bills: %w", err)
	}
	var out []OrderBill
	for rows.Next() {
		var b OrderBill
		if err := rows.Scan(&b.ID, &b.POID, &b.BillKey, &b.InvoiceRef, &b.Cents, &b.BilledOn, &b.AheadCents); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read bill: %w", err)
		}
		// A bill with nothing open is fully settled until the books say otherwise.
		b.PaidCents = b.Cents
		out = append(out, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list bills: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	asOf, err := openBillsAsOf(ctx, q, ws)
	if err != nil {
		return nil, err
	}
	open, err := accounting.OpenBills(ctx, q, int64(ws), asOf)
	if err != nil {
		return nil, fmt.Errorf("read open bills: %w", err)
	}
	byKey := make(map[string]accounting.OpenBill, len(open))
	for _, ob := range open {
		byKey[ob.Key] = ob
	}
	for i := range out {
		if ob, ok := byKey[out[i].BillKey]; ok {
			out[i].PaidCents, out[i].CreditCents, out[i].OwedCents = ob.PaidCents, ob.CreditCents, ob.OpenCents
		}
	}
	return out, nil
}

// PayAccount is an account a supplier can be paid from.
type PayAccount struct {
	ID   int64
	Code string
	Name string
}

// PayAccounts lists the business's active accounts that can pay a
// supplier, creating cash on hand and checking first if the business has
// never posted to them (as a bill creates inventory and payables).
func PayAccounts(ctx context.Context, pool *pgxpool.Pool, ws int) ([]PayAccount, error) {
	for _, a := range accounting.StarterCatalog() {
		if a.Code != "1100" && a.Code != "1110" {
			continue
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (workspace_id, code) DO NOTHING`,
			ws, a.Code, a.Name, a.Group, a.NormalSide); err != nil {
			return nil, fmt.Errorf("ensure account %s: %w", a.Code, err)
		}
	}
	rows, err := pool.Query(ctx, `
		SELECT id, code, name FROM accounting_accounts
		WHERE workspace_id = $1 AND code = ANY($2) AND active AND archived_at IS NULL
		ORDER BY array_position($2, code)`, ws, PayFromCodes)
	if err != nil {
		return nil, fmt.Errorf("list pay accounts: %w", err)
	}
	defer rows.Close()
	var out []PayAccount
	for rows.Next() {
		var a PayAccount
		if err := rows.Scan(&a.ID, &a.Code, &a.Name); err != nil {
			return nil, fmt.Errorf("read pay account: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SupplierPayInput pays one bill of an order. Key is the form's one-time
// key: submitting the same payment twice pays once.
type SupplierPayInput struct {
	BillID    int64
	Cents     int64
	AccountID int64
	// On is the business date. Zero means today, or, when this key already
	// paid, the day it paid on: a form sent again after midnight is the same
	// payment (#1354).
	On  time.Time
	Key string
	// Now is the clock used when On is zero; zero means time.Now().
	Now time.Time
}

// SupplierPayResult is what a payment did.
type SupplierPayResult struct {
	JournalID int64
	Duplicate bool
}

// PaySupplierBill pays part or all of one bill recorded on an order, from
// one of the business's cash, bank or credit card accounts: one journal
// debits accounts payable and credits the account paid from. The bill and
// the account are read from this business only, so a form cannot name
// another business's bill. Owners and admins only. More than is still
// owed is refused and nothing posts.
func PaySupplierBill(ctx context.Context, pool *pgxpool.Pool, ws int, poID int64, in SupplierPayInput, by domain.User) (SupplierPayResult, error) {
	switch {
	case !validReceiptKey(in.Key):
		return SupplierPayResult{}, ErrPOKey
	case in.Cents <= 0 || in.Cents > maxCents:
		return SupplierPayResult{}, ErrPayAmount
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return SupplierPayResult{}, err
	}
	var billKey string
	err := pool.QueryRow(ctx, `SELECT bill_key FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2 AND id = $3`,
		ws, poID, in.BillID).Scan(&billKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupplierPayResult{}, ErrBillNotOnPurchase
	}
	if err != nil {
		return SupplierPayResult{}, fmt.Errorf("read bill: %w", err)
	}
	var code string
	err = pool.QueryRow(ctx, `SELECT code FROM accounting_accounts WHERE workspace_id = $1 AND id = $2 AND active AND archived_at IS NULL`,
		ws, in.AccountID).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupplierPayResult{}, ErrPayAccount
	}
	if err != nil {
		return SupplierPayResult{}, fmt.Errorf("read pay account: %w", err)
	}
	allowed := false
	for _, c := range PayFromCodes {
		allowed = allowed || c == code
	}
	if !allowed {
		return SupplierPayResult{}, ErrPayAccount
	}
	pay := func(day time.Time) (accounting.Posted, error) {
		return accounting.PayBills(ctx, pool, accounting.VendorPayment{
			WorkspaceID: int64(ws), Ref: "po-pay-" + in.Key, Date: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC),
			PaymentAccountID: in.AccountID, Bills: []accounting.BillAmount{{BillKey: billKey, Cents: in.Cents}},
		}, int64(by.ID))
	}
	paidOn := func() (time.Time, bool, error) {
		return accounting.PaymentDate(ctx, pool, int64(ws), "po-pay-"+in.Key)
	}
	day := in.On
	if day.IsZero() {
		var found bool
		if day, found, err = paidOn(); err == nil && !found {
			day, err = businessDay(ctx, pool, ws, in.Now)
		}
		if err != nil {
			return SupplierPayResult{}, err
		}
	}
	posted, err := pay(day)
	if in.On.IsZero() && errors.Is(err, accounting.ErrReplayConflict) {
		// Both were sent at once, one on each side of midnight.
		if first, found, dateErr := paidOn(); dateErr == nil && found && !first.Equal(day) {
			posted, err = pay(first)
		}
	}
	switch {
	case errors.Is(err, accounting.ErrOverpayment):
		return SupplierPayResult{}, ErrPayMoreThanOwed
	case errors.Is(err, accounting.ErrPeriodClosed):
		return SupplierPayResult{}, ErrPayPeriodClosed
	case errors.Is(err, accounting.ErrReplayConflict):
		return SupplierPayResult{}, ErrPayKeyUsed
	case errors.Is(err, accounting.ErrNotApprover):
		return SupplierPayResult{}, ErrNotManager
	case errors.Is(err, accounting.ErrAccount):
		return SupplierPayResult{}, ErrPayAccount
	case err != nil:
		return SupplierPayResult{}, fmt.Errorf("pay bill: %w", err)
	}
	return SupplierPayResult{JournalID: posted.JournalID, Duplicate: posted.Replayed}, nil
}
