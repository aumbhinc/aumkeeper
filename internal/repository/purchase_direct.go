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
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	// ErrPurchaseBusy: another form is recording this supplier's invoice
	// right now. Nothing was recorded by this one.
	ErrPurchaseBusy = errors.New("that supplier invoice is being recorded from another form")
	// ErrPurchasePool: the database pool is too small to claim an invoice
	// number while the purchase is recorded. Nothing was recorded.
	ErrPurchasePool = errors.New("recording a purchase with an invoice number needs a pool of 3 database connections")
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

// MaxPurchaseInvoice is the longest invoice number a purchase takes: what a
// receipt's reference holds beside the order's label, so that a delivery
// that was never billed is found by its number.
const MaxPurchaseInvoice = 60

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
		if !l.validCount() || l.UnitCostCents < 0 || l.UnitCostCents > maxCents/int64(l.Units) {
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
	// SupplierAdded is set when this call added the supplier, also when it
	// then failed before there was an order.
	SupplierAdded bool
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
// Failed means this call made no order: nothing was bought, though a new
// supplier may have been added (SupplierAdded).
//
// A delivery whose invoice number this supplier already used is refused with
// ErrSupplierInvoiceUsed before anything is received, also when an earlier
// attempt with this key already made the order (Failed is then the receive
// step). Two forms with the same
// supplier and number wait for each other, so only one of them receives.
func RecordPurchase(ctx context.Context, pool *pgxpool.Pool, ws int, in DirectPurchaseInput, by domain.User) (DirectPurchase, error) {
	in.InvoiceRef = strings.Join(strings.Fields(in.InvoiceRef), " ")
	in.AheadReason = strings.Join(strings.Fields(in.AheadReason), " ")
	if !validReceiptKey(in.Key) || len(in.Key) > maxPurchaseKey {
		return DirectPurchase{}, ErrPOKey
	}
	if utf8.RuneCountInString(in.InvoiceRef) > MaxPurchaseInvoice {
		return DirectPurchase{}, ErrPOText
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return DirectPurchase{}, err
	}
	release, err := claimInvoice(ctx, pool, ws, in)
	if err != nil {
		return DirectPurchase{}, err
	}
	defer release()
	res := DirectPurchase{}
	if res.Order, err = PurchaseByKey(ctx, pool, ws, in.Key); errors.Is(err, ErrNotFound) {
		res.Order, res.SupplierAdded, err = orderPurchase(ctx, pool, ws, in, by)
	}
	if err != nil {
		return DirectPurchase{SupplierAdded: res.SupplierAdded}, err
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
		// The order may be left from an attempt that was cut off, and the
		// delivery entered on another form since.
		used, err := InvoiceUsed(ctx, pool, ws, o.SupplierID, in.InvoiceRef, o.ID)
		if err != nil {
			return refused(PurchaseStepReceive, err)
		}
		if used.OrderID != 0 {
			return refused(PurchaseStepReceive, ErrSupplierInvoiceUsed)
		}
		approved, err := onceMore(func() (PurchaseOrder, error) { return ApprovePurchaseOrder(ctx, pool, ws, o.ID, by) })
		if err != nil {
			return refused(PurchaseStepReceive, err)
		}
		res.Order = approved
		delivery := POReceiveInput{Key: purchaseKey("rcv", in.Key), VendorRef: in.InvoiceRef}
		for _, l := range approved.Lines {
			delivery.Lines = append(delivery.Lines, POReceiveLine{LineID: l.ID, Units: l.OrderedUnits})
		}
		got, err := onceMore(func() (POReceiveResult, error) { return ReceivePurchaseOrder(ctx, pool, ws, o.ID, delivery, by) })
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
		paid, err := onceMore(func() (SupplierPayResult, error) {
			return PaySupplierBill(ctx, pool, ws, o.ID, SupplierPayInput{
				BillID: bill.ID, Cents: bill.Cents, AccountID: in.PayAccountID, Key: purchaseKey("pay", in.Key), Now: in.Now,
			}, by)
		})
		if err != nil {
			return refused(PurchaseStepPay, err)
		}
		res.Paid = true
		repeated = repeated && paid.Duplicate
	}
	res.Repeated = repeated
	return res, nil
}

// onceMore runs a step again when Postgres stopped it to break a deadlock:
// it was rolled back whole, and its key keeps it from being done twice.
func onceMore[T any](step func() (T, error)) (T, error) {
	v, err := step()
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		return step()
	}
	return v, err
}

const (
	claimWait  = 10 * time.Second
	claimRetry = 50 * time.Millisecond
)

// claimSlots limits how many claims this machine holds. A claim keeps a
// connection while its purchase needs another, so claims must never take the
// whole pool (10 by default); with two, a pool of three is enough.
var claimSlots = make(chan struct{}, 2)

const minPurchaseConns = 3

var smallPoolLogged sync.Once

// claimInvoice keeps any other form, on either machine, from recording the
// same supplier's invoice number until release is called. The claim is on the
// supplier's name, which a supplier that is still to be added has too. A
// purchase without a number has nothing to claim.
func claimInvoice(ctx context.Context, pool *pgxpool.Pool, ws int, in DirectPurchaseInput) (release func(), err error) {
	none := func() {}
	name := cleanSupplier(SupplierInput{Name: in.SupplierName}).Name
	if in.InvoiceRef == "" {
		return none, nil
	}
	if n := pool.Stat().MaxConns(); n < minPurchaseConns {
		smallPoolLogged.Do(func() {
			log.Printf("❌ Purchases with an invoice number are refused: the database pool allows %d connections and they need %d (DB_MAX_CONNS)", n, minPurchaseConns)
		})
		return nil, ErrPurchasePool
	}
	if in.SupplierID != 0 {
		err := pool.QueryRow(ctx, `SELECT btrim(name) FROM suppliers WHERE workspace_id = $1 AND id = $2`, ws, in.SupplierID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return none, nil // refused when the order is made
		}
		if err != nil {
			return nil, fmt.Errorf("read supplier: %w", err)
		}
	}
	const key = `hashtextextended('purchase_invoice:' || $1::bigint::text || ':' || lower($2::text) || ':' || lower($3::text), 0)`
	// try takes the claim if it is free. While it is not, no connection is
	// held.
	try := func() (func(), error) {
		select {
		case claimSlots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		leave := func() { <-claimSlots }
		conn, err := pool.Acquire(ctx)
		if err != nil {
			leave()
			return nil, fmt.Errorf("claim invoice: %w", err)
		}
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+key+`)`, ws, name, in.InvoiceRef).Scan(&got); err != nil {
			// The lock may have been taken all the same: it ends with the session.
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
			conn.Release()
			leave()
			return nil, fmt.Errorf("claim invoice: %w", err)
		}
		if !got {
			conn.Release()
			leave()
			return nil, nil
		}
		return func() {
			end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			var freed bool
			if err := conn.QueryRow(end, `SELECT pg_advisory_unlock(`+key+`)`, ws, name, in.InvoiceRef).Scan(&freed); err != nil || !freed {
				_ = conn.Conn().Close(end)
			}
			conn.Release()
			leave()
		}, nil
	}
	for deadline := time.Now().Add(claimWait); ; {
		release, err := try()
		if release != nil || err != nil {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, ErrPurchaseBusy
		}
		select {
		case <-time.After(claimRetry):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// PurchaseByKey is the order a purchase form recorded, or ErrNotFound.
func PurchaseByKey(ctx context.Context, pool *pgxpool.Pool, ws int, key string) (PurchaseOrder, error) {
	id, err := PurchaseOrderByKey(ctx, pool, ws, purchaseKey("ord", key))
	if err != nil {
		return PurchaseOrder{}, err
	}
	return GetPurchaseOrder(ctx, pool, ws, id)
}

// orderPurchase checks everything that can be checked beforehand, so that a
// slip in the form records nothing, and then creates the order. added says
// it added the supplier.
func orderPurchase(ctx context.Context, pool *pgxpool.Pool, ws int, in DirectPurchaseInput, by domain.User) (o PurchaseOrder, added bool, err error) {
	sum, ok := linesCents(in.Lines)
	switch {
	case !ok || len(in.Lines) == 0 || len(in.Lines) > maxPOLines:
		return PurchaseOrder{}, false, ErrPOLines
	case in.BillCents <= 0 || in.BillCents > maxCents:
		return PurchaseOrder{}, false, ErrBillAmount
	case in.TaxCents != nil && (*in.TaxCents < 0 || *in.TaxCents > in.BillCents):
		return PurchaseOrder{}, false, ErrBillTax
	case utf8.RuneCountInString(in.AheadReason) > 200:
		return PurchaseOrder{}, false, ErrPOText
	}
	// The rule RecordSupplierBill applies once the goods are in.
	goods := in.BillCents
	if in.TaxCents != nil {
		goods -= domain.RecoverableTax(in.TaxTreatment, *in.TaxCents)
	}
	if goods > sum {
		if !in.AcceptAhead {
			return PurchaseOrder{}, false, ErrBillExceedsReceived
		}
		if in.AheadReason == "" {
			return PurchaseOrder{}, false, ErrBillAheadReason
		}
	}
	var treatment string
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE((SELECT purchase_tax FROM business_finance_settings WHERE workspace_id = $1), 'unset')`, ws).Scan(&treatment); err != nil {
		return PurchaseOrder{}, false, fmt.Errorf("read tax setting: %w", err)
	}
	if treatment != cmp.Or(in.TaxTreatment, domain.PurchaseTaxUnset) || treatment == domain.PurchaseTaxUnset && in.TaxCents != nil {
		return PurchaseOrder{}, false, ErrBillTaxChanged
	}
	ids := map[int]bool{}
	for _, l := range in.Lines {
		if ids[l.ProductID] {
			return PurchaseOrder{}, false, ErrPOLines
		}
		ids[l.ProductID] = true
		var one int
		err := pool.QueryRow(ctx, `SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2 AND status = 'active'`, ws, l.ProductID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return PurchaseOrder{}, false, ErrPOProduct
		}
		if err != nil {
			return PurchaseOrder{}, false, fmt.Errorf("read product: %w", err)
		}
	}
	if in.PayAccountID != 0 {
		accounts, err := PayAccounts(ctx, pool, ws)
		if err != nil {
			return PurchaseOrder{}, false, err
		}
		found := false
		for _, a := range accounts {
			found = found || a.ID == in.PayAccountID
		}
		if !found {
			return PurchaseOrder{}, false, ErrPayAccount
		}
	}
	supplier := in.SupplierID
	if supplier == 0 {
		var archived bool
		if supplier, archived, err = SupplierByName(ctx, pool, ws, in.SupplierName); err != nil {
			return PurchaseOrder{}, false, err
		}
		if archived {
			return PurchaseOrder{}, false, ErrSupplierArchived
		}
	}
	// A received order can't be taken back, so a number this supplier already
	// used stops the purchase here and not at its bill.
	used, err := InvoiceUsed(ctx, pool, ws, supplier, in.InvoiceRef, 0)
	if err != nil {
		return PurchaseOrder{}, false, err
	}
	if used.OrderID != 0 {
		return PurchaseOrder{}, false, ErrSupplierInvoiceUsed
	}
	if supplier == 0 {
		s, err := CreateSupplier(ctx, pool, ws, SupplierInput{Name: in.SupplierName}, by)
		if errors.Is(err, ErrSupplierExists) { // added in the meantime
			supplier, _, err = SupplierByName(ctx, pool, ws, in.SupplierName)
		} else {
			supplier, added = s.ID, err == nil
		}
		if err != nil {
			return PurchaseOrder{}, false, err
		}
	}
	// Lines go in by product, the order in which sales lock products: two
	// purchases of the same products then never wait on each other in a
	// circle, neither here nor when the order is received line by line.
	lines := slices.SortedFunc(slices.Values(in.Lines), func(a, b POLineInput) int { return cmp.Compare(a.ProductID, b.ProductID) })
	// An order left behind by an attempt that was cut off says whose it is.
	note := PurchaseNote
	if in.InvoiceRef != "" {
		note += ", invoice " + in.InvoiceRef
	}
	o, err = onceMore(func() (PurchaseOrder, error) {
		return CreatePurchaseOrder(ctx, pool, ws, PurchaseOrderInput{
			SupplierID: supplier, Lines: lines, Note: note, Key: purchaseKey("ord", in.Key),
		}, by)
	})
	return o, added, err
}

// SupplierByName finds the business's supplier of that name, whatever its
// capitals and spaces: the live one, or else an archived one, or 0.
func SupplierByName(ctx context.Context, q poReader, ws int, name string) (id int64, archived bool, err error) {
	err = q.QueryRow(ctx, `SELECT id, archived_at IS NOT NULL FROM suppliers WHERE workspace_id = $1 AND lower(btrim(name)) = lower($2)
		ORDER BY archived_at IS NOT NULL, id DESC LIMIT 1`,
		ws, strings.Join(strings.Fields(name), " ")).Scan(&id, &archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("find supplier: %w", err)
	}
	return id, archived, nil
}

// samePurchase reports whether the order is what the form says was bought:
// the supplier and every product, unit, case size and cost.
func samePurchase(o PurchaseOrder, in DirectPurchaseInput) bool {
	if in.SupplierID != 0 && in.SupplierID != o.SupplierID ||
		in.SupplierID == 0 && !strings.EqualFold(cleanSupplier(SupplierInput{Name: in.SupplierName}).Name, strings.TrimSpace(o.SupplierName)) ||
		len(in.Lines) != len(o.Lines) {
		return false
	}
	want := map[POLineInput]bool{}
	for _, l := range in.Lines {
		l.PackUnits = l.pack()
		want[l] = true
	}
	for _, l := range o.Lines {
		if !want[POLineInput{ProductID: l.ProductID, Units: l.OrderedUnits, UnitCostCents: l.UnitCostCents, PackUnits: l.PackUnits}] {
			return false
		}
	}
	return true
}

// billPurchase records the purchase's bill once, and only while the order has
// no other.
func billPurchase(ctx context.Context, pool *pgxpool.Pool, ws int, poID int64, in DirectPurchaseInput, by domain.User) (POBill, error) {
	b, err := onceMore(func() (POBill, error) {
		return RecordSupplierBill(ctx, pool, ws, poID, POBillInput{
			Cents: in.BillCents, InvoiceRef: in.InvoiceRef, Key: purchaseKey("bill", in.Key), AcceptAhead: in.AcceptAhead, AheadReason: in.AheadReason,
			TaxCents: in.TaxCents, TaxTreatment: in.TaxTreatment, Now: in.Now, OnlyBill: true,
		}, by)
	})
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

// InvoiceUse is the order that already has a supplier's invoice number.
type InvoiceUse struct {
	OrderID int64 // 0 when no order has it
	Label   string
	// Unbilled is set when the order was received with that number and no
	// bill was ever recorded on it.
	Unbilled bool
}

// InvoiceUsed finds the order, other than except, that already has this
// supplier's invoice number: on its bill, or as the reference of a delivery
// that was never billed.
func InvoiceUsed(ctx context.Context, q poReader, ws int, supplierID int64, ref string, except int64) (InvoiceUse, error) {
	ref = strings.Join(strings.Fields(ref), " ")
	if ref == "" || supplierID == 0 {
		return InvoiceUse{}, nil
	}
	// A receipt's reference is the order's label, a space and what was typed.
	var u InvoiceUse
	var o PurchaseOrder
	err := q.QueryRow(ctx, `
		SELECT o.id, o.number, x.unbilled FROM (
			SELECT b.po_id, false AS unbilled FROM purchase_order_bills b
			WHERE b.workspace_id = $1 AND b.supplier_id = $2 AND lower(btrim(b.invoice_ref)) = lower($3)
			UNION ALL
			SELECT l.po_id, true FROM stock_receipts r
			JOIN purchase_order_lines l ON l.workspace_id = r.workspace_id AND l.id = r.po_line_id
			WHERE r.workspace_id = $1 AND strpos(r.vendor_ref, ' ') > 0
			  AND lower(substr(r.vendor_ref, strpos(r.vendor_ref, ' ') + 1)) = lower($3)
			  AND NOT EXISTS (SELECT 1 FROM purchase_order_bills b WHERE b.workspace_id = $1 AND b.po_id = l.po_id)) x
		JOIN purchase_orders o ON o.workspace_id = $1 AND o.id = x.po_id
		WHERE o.supplier_id = $2 AND o.id <> $4
		ORDER BY x.unbilled, o.id LIMIT 1`, ws, supplierID, ref, except).Scan(&u.OrderID, &o.Number, &u.Unbilled)
	if errors.Is(err, pgx.ErrNoRows) {
		return InvoiceUse{}, nil
	}
	if err != nil {
		return InvoiceUse{}, fmt.Errorf("find invoice: %w", err)
	}
	u.Label = o.Label()
	return u, nil
}

// anySpace matches the spaces strings.Fields does, which Postgres's \s alone
// does not: names pasted from a spreadsheet hold no-break spaces.
const anySpace = `[\s\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+`

// PurchaseProductsNamed finds the business's active products that typed text
// names: "Name (SKU)" as the purchase form lists them, a SKU, a barcode on
// the product itself (never one of its packs', which counts more units) or a
// whole name, in that order. More than one means the text does not say which.
func PurchaseProductsNamed(ctx context.Context, q poReader, ws int, text string) ([]int, error) {
	return productsNamed(ctx, q, ws, text, "")
}

// StockedProductsNamed is PurchaseProductsNamed among the products whose
// stock is tracked: what a purchase order can name, as PurchasableProducts
// lists it, never a made-to-order dish (#1158, #1395).
func StockedProductsNamed(ctx context.Context, q poReader, ws int, text string) ([]int, error) {
	return productsNamed(ctx, q, ws, text, " AND p.track_stock")
}

func productsNamed(ctx context.Context, q poReader, ws int, text, and string) ([]int, error) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, rank FROM (
			SELECT p.id, CASE
				WHEN lower(btrim(regexp_replace(p.name || ' (' || p.sku || ')', '`+anySpace+`', ' ', 'g'))) = lower($2) THEN 1
				WHEN lower(p.sku) = lower($2) THEN 2
				WHEN EXISTS (SELECT 1 FROM product_codes c WHERE c.workspace_id = $1 AND c.product_id = p.id
					AND c.pack_id IS NULL AND c.kind = 'barcode' AND c.code = $2) THEN 3
				WHEN lower(btrim(regexp_replace(p.name, '`+anySpace+`', ' ', 'g'))) = lower($2) THEN 4 END AS rank
			FROM products p WHERE p.workspace_id = $1 AND p.status = 'active'`+and+`) x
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
