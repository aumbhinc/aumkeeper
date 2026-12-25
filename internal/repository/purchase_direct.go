package repository

// A purchase recorded in one step (#1733): the delivery and its invoice came
// together and there was no order. It is an ordinary purchase order that is
// created, approved, received in full, billed and, when it was paid on the
// spot, paid, each by the function that already does that step. Nothing here
// moves stock or posts to the books itself.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors recording a purchase returns, besides those of its steps.
var (
	// ErrPurchaseFormUsed: the form's key already recorded something else
	// than what the form now says. What was recorded stands.
	ErrPurchaseFormUsed = errors.New("this form already recorded a different purchase")
	// ErrPurchaseBilled: someone billed the order by hand since the first
	// attempt, so billing it from the form would owe the supplier twice.
	ErrPurchaseBilled = errors.New("the order already has a bill that this form did not record")
)

// The steps of a purchase that can be refused after the order exists.
const (
	PurchaseStepReceive = "receive" // approving and receiving
	PurchaseStepBill    = "bill"
	PurchaseStepPay     = "pay"
)

// PurchaseNote marks an order that was recorded with its delivery.
const PurchaseNote = "Bought without an order"

// maxPurchaseKey leaves room for the step's own prefix, within the 40
// characters a delivery's key may have.
const maxPurchaseKey = 32

// Each step's key is the form's with the step's prefix, so sending the form
// again meets what the first attempt did at every step.
func purchaseKey(step, key string) string { return "buy-" + step + "-" + key }

// DirectPurchaseInput is a delivery with its invoice.
type DirectPurchaseInput struct {
	// SupplierID is one of the business's suppliers. Zero means the live
	// supplier called SupplierName, added when there is none.
	SupplierID   int64
	SupplierName string
	Lines        []POLineInput
	// The bill, as in POBillInput.
	BillCents    int64
	InvoiceRef   string
	TaxCents     *int64
	TaxTreatment string
	AcceptAhead  bool
	AheadReason  string
	// PayAccountID is what the whole bill was paid from; zero means it is
	// owed.
	PayAccountID int64
	// Key is the form's one-time key, 16 to 32 letters, digits, - or _.
	Key string
	// Now is the clock; zero means time.Now().
	Now time.Time
}

// linesCents is what the lines cost together, or false when a line or the
// sum is out of range.
func linesCents(lines []POLineInput) (int64, bool) {
	var sum int64
	for _, l := range lines {
		if l.Units <= 0 || l.Units > MaxReceiptUnits || l.UnitCostCents < 0 || l.UnitCostCents > maxCents/int64(l.Units) {
			return 0, false
		}
		if sum += int64(l.Units) * l.UnitCostCents; sum > maxCents {
			return 0, false
		}
	}
	return sum, true
}

// DirectPurchase is what has been recorded of a purchase, by this call or an
// earlier one with the same key.
type DirectPurchase struct {
	Order    PurchaseOrder
	Received bool
	Bill     *POBill
	Paid     bool
	// Repeated is set when an earlier call had recorded all of it.
	Repeated bool
	// Failed is the step that was refused, with RecordPurchase's error
	// saying why; "" when none was. The steps before it stand.
	Failed string
}

// RecordPurchase records a delivery that came with its invoice: the order,
// the stock and its cost, the bill, and the payment if there was one. Owners
// and admins only.
//
// Each step commits on its own. When one is refused, the result says which
// (Failed) and the ones before it stand: a delivery whose bill is refused is
// an order that was received and not billed yet. Calling again with the same
// key finishes what is missing and repeats nothing. An error with an empty
// Failed means there is no order: nothing was bought.
func RecordPurchase(ctx context.Context, pool *pgxpool.Pool, ws int, in DirectPurchaseInput, by domain.User) (DirectPurchase, error) {
	in.InvoiceRef = strings.Join(strings.Fields(in.InvoiceRef), " ")
	in.AheadReason = strings.Join(strings.Fields(in.AheadReason), " ")
	if !validReceiptKey(in.Key) || len(in.Key) > maxPurchaseKey {
		return DirectPurchase{}, ErrPOKey
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return DirectPurchase{}, err
	}
	res := DirectPurchase{}
	var err error
	if res.Order, err = PurchaseByKey(ctx, pool, ws, in.Key); errors.Is(err, ErrNotFound) {
		res.Order, err = orderPurchase(ctx, pool, ws, in, by)
	}
	if err != nil {
		return DirectPurchase{}, err
	}
	o := res.Order
	refused := func(step string, err error) (DirectPurchase, error) {
		res.Failed = step
		return res, err
	}
	res.Received = o.Status == POStatusReceived
	if !samePurchase(o, in) {
		return refused(PurchaseStepReceive, ErrPurchaseFormUsed)
	}

	repeated := res.Received
	if !res.Received {
		if o, err = ApprovePurchaseOrder(ctx, pool, ws, o.ID, by); err != nil {
			return refused(PurchaseStepReceive, err)
		}
		delivery := POReceiveInput{Key: purchaseKey("rcv", in.Key)}
		if utf8.RuneCountInString(in.InvoiceRef) <= 60 {
			delivery.VendorRef = in.InvoiceRef
		}
		for _, l := range o.Lines {
			delivery.Lines = append(delivery.Lines, POReceiveLine{LineID: l.ID, Units: l.OrderedUnits})
		}
		got, err := ReceivePurchaseOrder(ctx, pool, ws, o.ID, delivery, by)
		if err != nil {
			return refused(PurchaseStepReceive, err)
		}
		res.Order, res.Received, repeated = got.Order, true, got.Duplicate
	}

	bill, err := billPurchase(ctx, pool, ws, o.ID, in, by)
	if err != nil {
		return refused(PurchaseStepBill, err)
	}
	res.Bill = &bill
	repeated = repeated && bill.Duplicate

	if in.PayAccountID != 0 {
		paid, err := PaySupplierBill(ctx, pool, ws, o.ID, SupplierPayInput{
			BillID: bill.ID, Cents: bill.Cents, AccountID: in.PayAccountID, Key: purchaseKey("pay", in.Key), Now: in.Now,
		}, by)
		if err != nil {
			return refused(PurchaseStepPay, err)
		}
		res.Paid = true
		repeated = repeated && paid.Duplicate
	}
	res.Repeated = repeated
	return res, nil
}

// PurchaseByKey is the order a purchase form recorded, or ErrNotFound.
func PurchaseByKey(ctx context.Context, pool *pgxpool.Pool, ws int, key string) (PurchaseOrder, error) {
	var id int64
	err := pool.QueryRow(ctx, `SELECT id FROM purchase_orders WHERE workspace_id = $1 AND request_key = $2`,
		ws, purchaseKey("ord", key)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return PurchaseOrder{}, ErrNotFound
	}
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("read purchase: %w", err)
	}
	return GetPurchaseOrder(ctx, pool, ws, id)
}

// orderPurchase checks everything that can be checked beforehand, so that a
// slip in the form records nothing, and then creates the order.
func orderPurchase(ctx context.Context, pool *pgxpool.Pool, ws int, in DirectPurchaseInput, by domain.User) (PurchaseOrder, error) {
	sum, ok := linesCents(in.Lines)
	switch {
	case !ok || len(in.Lines) == 0 || len(in.Lines) > maxPOLines:
		return PurchaseOrder{}, ErrPOLines
	case in.BillCents <= 0 || in.BillCents > maxCents:
		return PurchaseOrder{}, ErrBillAmount
	case in.TaxCents != nil && (*in.TaxCents < 0 || *in.TaxCents > in.BillCents):
		return PurchaseOrder{}, ErrBillTax
	case utf8.RuneCountInString(in.InvoiceRef) > 80 || utf8.RuneCountInString(in.AheadReason) > 200:
		return PurchaseOrder{}, ErrPOText
	}
	// The rule RecordSupplierBill applies once the goods are in.
	goods := in.BillCents
	if in.TaxCents != nil {
		goods -= domain.RecoverableTax(in.TaxTreatment, *in.TaxCents)
	}
	if goods > sum {
		if !in.AcceptAhead {
			return PurchaseOrder{}, ErrBillExceedsReceived
		}
		if in.AheadReason == "" {
			return PurchaseOrder{}, ErrBillAheadReason
		}
	}
	var treatment string
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE((SELECT purchase_tax FROM business_finance_settings WHERE workspace_id = $1), 'unset')`, ws).Scan(&treatment); err != nil {
		return PurchaseOrder{}, fmt.Errorf("read tax setting: %w", err)
	}
	if treatment != cmp.Or(in.TaxTreatment, domain.PurchaseTaxUnset) || treatment == domain.PurchaseTaxUnset && in.TaxCents != nil {
		return PurchaseOrder{}, ErrBillTaxChanged
	}
	ids := map[int]bool{}
	for _, l := range in.Lines {
		if ids[l.ProductID] {
			return PurchaseOrder{}, ErrPOLines
		}
		ids[l.ProductID] = true
		var one int
		err := pool.QueryRow(ctx, `SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2 AND status = 'active'`, ws, l.ProductID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return PurchaseOrder{}, ErrPOProduct
		}
		if err != nil {
			return PurchaseOrder{}, fmt.Errorf("read product: %w", err)
		}
	}
	if in.PayAccountID != 0 {
		accounts, err := PayAccounts(ctx, pool, ws)
		if err != nil {
			return PurchaseOrder{}, err
		}
		found := false
		for _, a := range accounts {
			found = found || a.ID == in.PayAccountID
		}
		if !found {
			return PurchaseOrder{}, ErrPayAccount
		}
	}
	supplier := in.SupplierID
	if supplier == 0 {
		s, err := supplierNamed(ctx, pool, ws, in.SupplierName, by)
		if err != nil {
			return PurchaseOrder{}, err
		}
		supplier = s
	}
	return CreatePurchaseOrder(ctx, pool, ws, PurchaseOrderInput{
		SupplierID: supplier, Lines: in.Lines, Note: PurchaseNote, Key: purchaseKey("ord", in.Key),
	}, by)
}

// SupplierByName finds the business's live supplier of that name, whatever
// its capitals and spaces, or 0.
func SupplierByName(ctx context.Context, q poReader, ws int, name string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `SELECT id FROM suppliers WHERE workspace_id = $1 AND archived_at IS NULL AND lower(btrim(name)) = lower($2)`,
		ws, strings.Join(strings.Fields(name), " ")).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("find supplier: %w", err)
	}
	return id, nil
}

// supplierNamed is the live supplier of that name, added if there is none.
func supplierNamed(ctx context.Context, pool *pgxpool.Pool, ws int, name string, by domain.User) (int64, error) {
	id, err := SupplierByName(ctx, pool, ws, name)
	if err != nil || id != 0 {
		return id, err
	}
	s, err := CreateSupplier(ctx, pool, ws, SupplierInput{Name: name}, by)
	if errors.Is(err, ErrSupplierExists) { // added in the meantime
		if id, err = SupplierByName(ctx, pool, ws, name); err == nil && id == 0 {
			err = ErrSupplierExists
		}
		return id, err
	}
	return s.ID, err
}

// samePurchase reports whether the order is what the form says was bought:
// the supplier and every product, unit and cost.
func samePurchase(o PurchaseOrder, in DirectPurchaseInput) bool {
	if in.SupplierID != 0 && in.SupplierID != o.SupplierID ||
		in.SupplierID == 0 && !strings.EqualFold(cleanSupplier(SupplierInput{Name: in.SupplierName}).Name, strings.TrimSpace(o.SupplierName)) ||
		len(in.Lines) != len(o.Lines) {
		return false
	}
	want := map[POLineInput]bool{}
	for _, l := range in.Lines {
		want[l] = true
	}
	for _, l := range o.Lines {
		if !want[POLineInput{ProductID: l.ProductID, Units: l.OrderedUnits, UnitCostCents: l.UnitCostCents}] {
			return false
		}
	}
	return true
}

// billPurchase records the purchase's bill once.
func billPurchase(ctx context.Context, pool *pgxpool.Pool, ws int, poID int64, in DirectPurchaseInput, by domain.User) (POBill, error) {
	key := purchaseKey("bill", in.Key)
	var ours, others bool
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(bool_or(request_key = $3), false), COALESCE(bool_or(request_key <> $3), false)
		FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2`, ws, poID, key).Scan(&ours, &others); err != nil {
		return POBill{}, fmt.Errorf("read bills: %w", err)
	}
	if others && !ours {
		return POBill{}, ErrPurchaseBilled
	}
	b, err := RecordSupplierBill(ctx, pool, ws, poID, POBillInput{
		Cents: in.BillCents, InvoiceRef: in.InvoiceRef, Key: key, AcceptAhead: in.AcceptAhead, AheadReason: in.AheadReason,
		TaxCents: in.TaxCents, TaxTreatment: in.TaxTreatment, Now: in.Now,
	}, by)
	if err != nil {
		return POBill{}, err
	}
	sameTax := (b.TaxCents == nil) == (in.TaxCents == nil) && (b.TaxCents == nil || *b.TaxCents == *in.TaxCents)
	if b.Duplicate && (b.Cents != in.BillCents || !strings.EqualFold(b.InvoiceRef, in.InvoiceRef) || !sameTax ||
		b.TaxTreatment != cmp.Or(in.TaxTreatment, domain.PurchaseTaxUnset)) {
		return POBill{}, ErrPurchaseFormUsed
	}
	return b, nil
}

// OrderWithInvoice is the order on which this supplier's invoice number is
// already recorded, or 0.
func OrderWithInvoice(ctx context.Context, q poReader, ws int, supplierID int64, ref string) (id int64, label string, err error) {
	ref = strings.Join(strings.Fields(ref), " ")
	if ref == "" || supplierID == 0 {
		return 0, "", nil
	}
	var o PurchaseOrder
	err = q.QueryRow(ctx, `
		SELECT o.id, o.number FROM purchase_order_bills b
		JOIN purchase_orders o ON o.workspace_id = b.workspace_id AND o.id = b.po_id
		WHERE b.workspace_id = $1 AND b.supplier_id = $2 AND lower(btrim(b.invoice_ref)) = lower($3)`, ws, supplierID, ref).Scan(&o.ID, &o.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("find invoice: %w", err)
	}
	return o.ID, o.Label(), nil
}

// PurchaseProductsNamed finds the business's active products that typed text
// names: "Name (SKU)" as the purchase form lists them, a SKU, a barcode on
// the product itself (never one of its packs', which counts more units) or a
// whole name, in that order. More than one means the text does not say which.
func PurchaseProductsNamed(ctx context.Context, q poReader, ws int, text string) ([]int, error) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, rank FROM (
			SELECT p.id, CASE
				WHEN lower(regexp_replace(btrim(p.name || ' (' || p.sku || ')'), '\s+', ' ', 'g')) = lower($2) THEN 1
				WHEN lower(p.sku) = lower($2) THEN 2
				WHEN EXISTS (SELECT 1 FROM product_codes c WHERE c.workspace_id = $1 AND c.product_id = p.id
					AND c.pack_id IS NULL AND c.kind = 'barcode' AND c.code = $2) THEN 3
				WHEN lower(regexp_replace(btrim(p.name), '\s+', ' ', 'g')) = lower($2) THEN 4 END AS rank
			FROM products p WHERE p.workspace_id = $1 AND p.status = 'active') x
		WHERE rank IS NOT NULL ORDER BY rank, id LIMIT 20`, ws, text)
	if err != nil {
		return nil, fmt.Errorf("find product: %w", err)
	}
	defer rows.Close()
	var ids []int
	best := 0
	for rows.Next() {
		var id, rank int
		if err := rows.Scan(&id, &rank); err != nil {
			return nil, fmt.Errorf("read product: %w", err)
		}
		if best == 0 {
			best = rank
		}
		if rank == best {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}
