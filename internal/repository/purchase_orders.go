package repository

// Suppliers and purchase orders (#538, #457).
//
// Ordering moves no stock and posts nothing: a draft, an approval and a
// send are a plan. Stock, the averaged product cost and the stock movement
// change only when a delivery is received against an order line, and that
// goes through ReceiveStockTx (#434), so each received line is exactly one
// receipt, one movement and one cost change in the order's own transaction.
// A delivery form that is submitted twice receives once.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Purchase order statuses.
const (
	POStatusDraft          = "draft"
	POStatusApproved       = "approved"
	POStatusSent           = "sent"
	POStatusPartlyReceived = "partly_received"
	POStatusReceived       = "received"
	POStatusCancelled      = "cancelled"
)

// Errors purchase orders return. Handlers turn them into form messages.
var (
	ErrNotManager          = errors.New("only an owner or admin can do this")
	ErrNotMember           = errors.New("you are not a member of this business")
	ErrSupplierName        = errors.New("a supplier needs a name")
	ErrSupplierText        = errors.New("a supplier field is too long or out of range")
	ErrSupplierExists      = errors.New("a supplier with that name already exists")
	ErrSupplierArchived    = errors.New("that supplier is archived")
	ErrPOKey               = errors.New("order form key is missing or malformed")
	ErrPOText              = errors.New("order note or reference is too long")
	ErrPOLines             = errors.New("an order needs 1 to 200 lines, each a different product with whole units above zero, a case size and a cost in range")
	ErrPOProduct           = errors.New("a product on the order is not an active product of this business")
	ErrPOChanged           = errors.New("there is more of a product in stock or on order than was shown")
	ErrPOState             = errors.New("the order is not in a state that allows that")
	ErrPOReceiveLine       = errors.New("a received line is not on this order")
	ErrOverReceipt         = errors.New("more units than are still outstanding on the order line")
	ErrBillAmount          = errors.New("bill amount is out of range")
	ErrBillExceedsReceived = errors.New("the bill is for more than has been received on this order")
	ErrBillAheadReason     = errors.New("say why the bill is ahead of the delivery")
	ErrBillKeyUsed         = errors.New("bill form key was used for another order")
	ErrSupplierInvoiceUsed = errors.New("that supplier invoice was already recorded")
	ErrNoInventoryAccount  = errors.New("the books have no active inventory or accounts payable account")
	ErrNoReorder           = errors.New("no product needs reordering")
	ErrBillTax             = errors.New("the tax on a bill is from zero to the bill's total")
	ErrBillTaxChanged      = errors.New("how tax on purchases is treated changed since the bill was entered")
	ErrBillTaxAccount      = errors.New("the books' recoverable tax account is archived, or its code is used for something else")
	ErrBillPeriodClosed    = errors.New("the books are closed for that date: record the bill on a later date")
)

const (
	maxPOLines     = 200
	maxPOReceiveID = 40 // a submission key leaves room for the line suffix
	maxCents       = 99_999_999_999
)

// Supplier is a business's vendor.
type Supplier struct {
	ID           int64
	Name         string
	ContactName  string
	Email        string
	Phone        string
	Terms        string
	LeadTimeDays int
	Notes        string
	// Kind is one of the SupplierKind constants.
	Kind    string
	Address string
	Website string
	// AccountNumber is the business's own number with the supplier, not a
	// bank account.
	AccountNumber string
	Archived      bool
	CreatedAt     time.Time
}

// SupplierInput is the supplier form.
type SupplierInput struct {
	Name         string
	ContactName  string
	Email        string
	Phone        string
	Terms        string
	LeadTimeDays int
	Notes        string
	// Kind "" is stock for sale, as every supplier was before kinds.
	Kind          string
	Address       string
	Website       string
	AccountNumber string
}

// POLine is one product on an order. It counts in the unit it was ordered in:
// OrderedUnits, ReceivedUnits and CancelledUnits are single units when
// PackUnits is 1, and cases of PackUnits when it is more, and UnitCostCents is
// the cost of one of those, a whole case on a case line (#1743). So a count
// times UnitCostCents is exact money as it stands, and a count is stock units
// only through the Stock methods.
type POLine struct {
	ID             int64
	ProductID      int
	SKU            string
	Name           string
	OrderedUnits   int
	ReceivedUnits  int
	CancelledUnits int
	UnitCostCents  int64
	// PackUnits is how many stock units one of what the line counts holds: 1
	// for single units, as is a line that leaves it 0.
	PackUnits int
}

// Outstanding is what is still expected, in the line's own unit: ordered less
// received and cancelled.
func (l POLine) Outstanding() int { return l.OrderedUnits - l.ReceivedUnits - l.CancelledUnits }

func (l POLine) pack() int { return cmp.Or(l.PackUnits, 1) }

// ByCase reports whether the line counts cases.
func (l POLine) ByCase() bool { return l.PackUnits > 1 }

// StockOrdered is OrderedUnits in stock units.
func (l POLine) StockOrdered() int { return l.OrderedUnits * l.pack() }

// StockReceived is ReceivedUnits in stock units.
func (l POLine) StockReceived() int { return l.ReceivedUnits * l.pack() }

// StockOutstanding is Outstanding in stock units.
func (l POLine) StockOutstanding() int { return l.Outstanding() * l.pack() }

// poStockOutstandingSQL is StockOutstanding for a purchase_order_lines row l.
const poStockOutstandingSQL = `((l.ordered_units - l.received_units - l.cancelled_units) * l.pack_units)`

// PurchaseOrder is an order to one supplier.
type PurchaseOrder struct {
	ID           int64
	Number       int
	SupplierID   int64
	SupplierName string
	Status       string
	ExpectedOn   *time.Time
	Note         string
	Lines        []POLine
	CreatedAt    time.Time
	ApprovedAt   *time.Time
	SentAt       *time.Time
	CancelledAt  *time.Time
	// Duplicate is set when the form key had already made this order.
	Duplicate bool
}

// Label is the order's number as printed: PO-0007.
func (o PurchaseOrder) Label() string { return fmt.Sprintf("PO-%04d", o.Number) }

// OrderedCents is what the order was for, at the agreed costs.
func (o PurchaseOrder) OrderedCents() int64 {
	var c int64
	for _, l := range o.Lines {
		c += int64(l.OrderedUnits) * l.UnitCostCents
	}
	return c
}

// OutstandingUnits is how many stock units are still expected: the one unit
// that lines of cases and lines of single units add up in.
func (o PurchaseOrder) OutstandingUnits() int {
	n := 0
	for _, l := range o.Lines {
		n += l.StockOutstanding()
	}
	return n
}

func poUnique(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func poCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

// poReader is what both a pool and a transaction can do.
type poReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// requireManager allows owners and admins: they create, approve, send and
// cancel orders and record supplier bills.
func requireManager(ctx context.Context, q querier, ws, userID int) error {
	var role string
	err := q.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotManager
	}
	if err != nil {
		return fmt.Errorf("read role: %w", err)
	}
	if role != domain.RoleOwner && role != domain.RoleAdmin {
		return ErrNotManager
	}
	return nil
}

// requireMember allows anyone in the business: staff can receive a delivery.
func requireMember(ctx context.Context, q querier, ws, userID int) error {
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, userID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotMember
	}
	if err != nil {
		return fmt.Errorf("read membership: %w", err)
	}
	return nil
}

// ---- Suppliers ----

func cleanSupplier(in SupplierInput) SupplierInput {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.ContactName = strings.Join(strings.Fields(in.ContactName), " ")
	in.Email = strings.TrimSpace(in.Email)
	in.Phone = strings.TrimSpace(in.Phone)
	in.Terms = strings.Join(strings.Fields(in.Terms), " ")
	in.Notes = strings.TrimSpace(strings.ReplaceAll(in.Notes, "\r\n", "\n"))
	in.Address = strings.Join(strings.Fields(in.Address), " ")
	in.Website = strings.TrimSpace(in.Website)
	in.AccountNumber = strings.Join(strings.Fields(in.AccountNumber), " ")
	if in.Kind == "" {
		in.Kind = SupplierKindInventory
	}
	return in
}

func validSupplier(in SupplierInput) error {
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 120:
		return ErrSupplierName
	case utf8.RuneCountInString(in.ContactName) > 120, utf8.RuneCountInString(in.Email) > 254,
		utf8.RuneCountInString(in.Phone) > 40, utf8.RuneCountInString(in.Terms) > 120,
		utf8.RuneCountInString(in.Notes) > 1000, in.LeadTimeDays < 0, in.LeadTimeDays > 365,
		utf8.RuneCountInString(in.Address) > 300, utf8.RuneCountInString(in.Website) > 200,
		utf8.RuneCountInString(in.AccountNumber) > 80:
		return ErrSupplierText
	case !ValidSupplierKind(in.Kind):
		return ErrSupplierKind
	}
	return nil
}

// CreateSupplier adds a supplier. Owners and admins only.
func CreateSupplier(ctx context.Context, pool *pgxpool.Pool, ws int, in SupplierInput, by domain.User) (Supplier, error) {
	in = cleanSupplier(in)
	if err := validSupplier(in); err != nil {
		return Supplier{}, err
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return Supplier{}, err
	}
	s := Supplier{Name: in.Name, ContactName: in.ContactName, Email: in.Email, Phone: in.Phone,
		Terms: in.Terms, LeadTimeDays: in.LeadTimeDays, Notes: in.Notes,
		Kind: in.Kind, Address: in.Address, Website: in.Website, AccountNumber: in.AccountNumber}
	err := pool.QueryRow(ctx, `
		INSERT INTO suppliers (workspace_id, name, contact_name, email, phone, terms, lead_time_days, notes, kind, address, website, account_number)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id, created_at`,
		ws, in.Name, in.ContactName, in.Email, in.Phone, in.Terms, in.LeadTimeDays, in.Notes,
		in.Kind, in.Address, in.Website, in.AccountNumber).Scan(&s.ID, &s.CreatedAt)
	if poUnique(err) {
		return Supplier{}, ErrSupplierExists
	}
	if err != nil {
		return Supplier{}, fmt.Errorf("create supplier: %w", err)
	}
	return s, nil
}

// ArchiveSupplier hides a supplier from new orders. Its orders, receipts and
// bills stay. Archiving twice is not an error.
func ArchiveSupplier(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, by domain.User) error {
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `UPDATE suppliers SET archived_at = COALESCE(archived_at, NOW()) WHERE workspace_id = $1 AND id = $2`, ws, id)
	if err != nil {
		return fmt.Errorf("archive supplier: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListSuppliers returns the business's suppliers by name.
func ListSuppliers(ctx context.Context, q poReader, ws int, includeArchived bool) ([]Supplier, error) {
	rows, err := q.Query(ctx, `
		SELECT `+supplierColumns+`
		FROM suppliers s WHERE s.workspace_id = $1 AND ($2 OR s.archived_at IS NULL) ORDER BY lower(s.name), s.id`, ws, includeArchived)
	if err != nil {
		return nil, fmt.Errorf("list suppliers: %w", err)
	}
	return pgx.CollectRows(rows, scanSupplier)
}

// supplierColumns are a suppliers row s, as scanSupplier reads it.
const supplierColumns = `s.id, s.name, s.contact_name, s.email, s.phone, s.terms, s.lead_time_days, s.notes,
	s.kind, s.address, s.website, s.account_number, s.archived_at IS NOT NULL, s.created_at`

func scanSupplier(r pgx.CollectableRow) (Supplier, error) {
	var s Supplier
	err := r.Scan(&s.ID, &s.Name, &s.ContactName, &s.Email, &s.Phone, &s.Terms, &s.LeadTimeDays, &s.Notes,
		&s.Kind, &s.Address, &s.Website, &s.AccountNumber, &s.Archived, &s.CreatedAt)
	return s, err
}

// ---- Purchase orders ----

// POLineInput is one line of a new order. With PackUnits above 1, Units counts
// cases of that many and UnitCostCents is the cost of one case, as on POLine.
type POLineInput struct {
	ProductID     int
	Units         int
	UnitCostCents int64
	// PackUnits is the case size; 0 and 1 are single units.
	PackUnits int
}

// pack is the line's case size, 1 for single units.
func (l POLineInput) pack() int { return cmp.Or(l.PackUnits, 1) }

// validCount reports whether the line's count and case size are in range,
// also as the stock units they come to.
func (l POLineInput) validCount() bool {
	return l.Units > 0 && l.Units <= MaxReceiptUnits && l.pack() >= 1 && l.pack() <= MaxPackUnits &&
		int64(l.Units)*int64(l.pack()) <= MaxReceiptUnits
}

// PurchaseOrderInput is a new order. Key makes creating it twice make one.
type PurchaseOrderInput struct {
	SupplierID int64
	Lines      []POLineInput
	ExpectedOn *time.Time
	Note       string
	Key        string
}

// CreatePurchaseOrder saves a draft order. It changes no stock and posts
// nothing. Owners and admins only. Reusing in.Key returns the first order
// with Duplicate set.
func CreatePurchaseOrder(ctx context.Context, pool *pgxpool.Pool, ws int, in PurchaseOrderInput, by domain.User) (PurchaseOrder, error) {
	out, err := createPurchaseOrders(ctx, pool, ws, []PurchaseOrderInput{in}, by, nil)
	if err != nil {
		return PurchaseOrder{}, err
	}
	return out[0], nil
}

// CreatePlannedOrders saves the draft orders of one buying plan, all of them
// or none, and returns their ids. form is the form's one-time key, at most 40
// characters, and takes the place of each order's own: when it already made
// orders, whatever they were, those come back with again set. shown is how
// many units of each product the owner saw in stock and in orders together.
// ErrPOChanged when there are more by now: somebody else ordered or received
// some, and these orders would buy them twice. Sales only make it fewer.
func CreatePlannedOrders(ctx context.Context, pool *pgxpool.Pool, ws int, form string, in []PurchaseOrderInput, shown map[int]int64, by domain.User) (ids []int64, again bool, err error) {
	if !validReceiptKey(form) || len(form) > maxPOReceiveID || len(in) == 0 {
		return nil, false, ErrPOKey
	}
	for i := range in {
		in[i].Key = fmt.Sprintf("%s-%d", form, i)
		// Deliveries lock products in line order.
		slices.SortFunc(in[i].Lines, func(a, b POLineInput) int { return cmp.Compare(a.ProductID, b.ProductID) })
	}
	errAgain := errors.New("form already used")
	out, err := onceMore(func() ([]PurchaseOrder, error) {
		return createPurchaseOrders(ctx, pool, ws, in, by, func(tx pgx.Tx) error {
			if ids, err = PurchaseOrdersOfForm(ctx, tx, ws, form); err != nil {
				return err
			}
			if len(ids) > 0 {
				return errAgain
			}
			return checkShown(ctx, tx, ws, in, shown)
		})
	})
	if errors.Is(err, errAgain) {
		return ids, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, o := range out {
		ids = append(ids, o.ID)
	}
	return ids, false, nil
}

// checkShown locks the products of planned orders and returns ErrPOChanged
// when there is more of one, in stock and in orders that are neither received
// nor cancelled, than was shown. It locks them in id order, as refunds and
// counts do: order lines lock them too, in the order they are added.
func checkShown(ctx context.Context, tx pgx.Tx, ws int, in []PurchaseOrderInput, shown map[int]int64) error {
	var products []int
	for _, o := range in {
		for _, l := range o.Lines {
			products = append(products, l.ProductID)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM products WHERE workspace_id = $1 AND id = ANY($2) ORDER BY id FOR KEY SHARE`, ws, products); err != nil {
		return fmt.Errorf("lock planned products: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT p.id, p.stock_quantity + COALESCE((
			SELECT SUM(`+poStockOutstandingSQL+`) FROM purchase_order_lines l
			JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
			WHERE l.workspace_id = $1 AND l.product_id = p.id AND o.status IN ('draft', 'approved', 'sent', 'partly_received')), 0)::bigint
		FROM products p WHERE p.workspace_id = $1 AND p.id = ANY($2)`, ws, products)
	if err != nil {
		return fmt.Errorf("read units on order: %w", err)
	}
	var id, now int64
	changed := false
	if _, err = pgx.ForEachRow(rows, []any{&id, &now}, func() error {
		changed = changed || now > shown[int(id)]
		return nil
	}); err != nil {
		return fmt.Errorf("read units on order: %w", err)
	}
	if changed {
		return ErrPOChanged
	}
	return nil
}

// createPurchaseOrders saves draft orders, all of them or none. first, when
// set, runs once this business's orders are locked and can still refuse.
func createPurchaseOrders(ctx context.Context, pool *pgxpool.Pool, ws int, in []PurchaseOrderInput, by domain.User, first func(pgx.Tx) error) ([]PurchaseOrder, error) {
	for i := range in {
		if err := in[i].check(); err != nil {
			return nil, err
		}
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return nil, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// One order is numbered at a time in a business, and a retry of the same
	// form sees the first attempt.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('purchase_orders:' || $1::bigint::text, 0))`, ws); err != nil {
		return nil, fmt.Errorf("lock numbering: %w", err)
	}
	if first != nil {
		if err := first(tx); err != nil {
			return nil, err
		}
	}
	var out []PurchaseOrder
	for _, o := range in {
		saved, err := createPurchaseOrder(ctx, tx, ws, o, by)
		if err != nil {
			return nil, err
		}
		out = append(out, saved)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return out, nil
}

// check tidies the order and refuses one that can't be saved.
func (in *PurchaseOrderInput) check() error {
	in.Note = strings.TrimSpace(in.Note)
	switch {
	case !validReceiptKey(in.Key):
		return ErrPOKey
	case utf8.RuneCountInString(in.Note) > 500:
		return ErrPOText
	case len(in.Lines) == 0 || len(in.Lines) > maxPOLines:
		return ErrPOLines
	}
	seen := map[int]bool{}
	for _, l := range in.Lines {
		if l.ProductID <= 0 || !l.validCount() || l.UnitCostCents < 0 || l.UnitCostCents > maxCents || seen[l.ProductID] {
			return ErrPOLines
		}
		seen[l.ProductID] = true
	}
	return nil
}

// createPurchaseOrder saves one checked order in the caller's transaction,
// which holds the numbering lock.
func createPurchaseOrder(ctx context.Context, tx pgx.Tx, ws int, in PurchaseOrderInput, by domain.User) (PurchaseOrder, error) {
	var prior int64
	err := tx.QueryRow(ctx, `SELECT id FROM purchase_orders WHERE workspace_id = $1 AND request_key = $2`, ws, in.Key).Scan(&prior)
	if err == nil {
		o, err := GetPurchaseOrder(ctx, tx, ws, prior)
		o.Duplicate = true
		return o, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return PurchaseOrder{}, fmt.Errorf("read prior order: %w", err)
	}
	var archived bool
	err = tx.QueryRow(ctx, `SELECT archived_at IS NOT NULL FROM suppliers WHERE workspace_id = $1 AND id = $2`, ws, in.SupplierID).Scan(&archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return PurchaseOrder{}, ErrNotFound
	}
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("read supplier: %w", err)
	}
	if archived {
		return PurchaseOrder{}, ErrSupplierArchived
	}
	for _, l := range in.Lines {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2 AND status = 'active'`, ws, l.ProductID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return PurchaseOrder{}, ErrPOProduct
		}
		if err != nil {
			return PurchaseOrder{}, fmt.Errorf("read product: %w", err)
		}
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO purchase_orders (workspace_id, supplier_id, number, expected_on, note, request_key, created_by)
		SELECT $1::bigint, $2::bigint, COALESCE(MAX(number), 0) + 1, $3::date, $4::text, $5::text, $6::bigint
		FROM purchase_orders WHERE workspace_id = $1
		RETURNING id`, ws, in.SupplierID, in.ExpectedOn, in.Note, in.Key, nullIfZero(by.ID)).Scan(&id)
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("create order: %w", err)
	}
	for _, l := range in.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO purchase_order_lines (workspace_id, po_id, product_id, ordered_units, unit_cost_cents, pack_units)
			VALUES ($1, $2, $3, $4, $5, $6)`, ws, id, l.ProductID, l.Units, l.UnitCostCents, l.pack()); err != nil {
			return PurchaseOrder{}, fmt.Errorf("add order line: %w", err)
		}
	}
	return GetPurchaseOrder(ctx, tx, ws, id)
}

// GetPurchaseOrder reads one order with its lines.
func GetPurchaseOrder(ctx context.Context, q poReader, ws int, id int64) (PurchaseOrder, error) {
	var o PurchaseOrder
	err := q.QueryRow(ctx, `
		SELECT o.id, o.number, o.supplier_id, s.name, o.status, o.expected_on, o.note,
		       o.created_at, o.approved_at, o.sent_at, o.cancelled_at
		FROM purchase_orders o
		JOIN suppliers s ON s.workspace_id = o.workspace_id AND s.id = o.supplier_id
		WHERE o.workspace_id = $1 AND o.id = $2`, ws, id).Scan(
		&o.ID, &o.Number, &o.SupplierID, &o.SupplierName, &o.Status, &o.ExpectedOn, &o.Note,
		&o.CreatedAt, &o.ApprovedAt, &o.SentAt, &o.CancelledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PurchaseOrder{}, ErrNotFound
	}
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("read order: %w", err)
	}
	rows, err := q.Query(ctx, `
		SELECT l.id, l.product_id, p.sku, p.name, l.ordered_units, l.received_units, l.cancelled_units, l.unit_cost_cents, l.pack_units
		FROM purchase_order_lines l
		JOIN products p ON p.workspace_id = l.workspace_id AND p.id = l.product_id
		WHERE l.workspace_id = $1 AND l.po_id = $2 ORDER BY l.id`, ws, id)
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("read order lines: %w", err)
	}
	o.Lines, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (POLine, error) {
		var l POLine
		err := r.Scan(&l.ID, &l.ProductID, &l.SKU, &l.Name, &l.OrderedUnits, &l.ReceivedUnits, &l.CancelledUnits, &l.UnitCostCents, &l.PackUnits)
		return l, err
	})
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("read order lines: %w", err)
	}
	return o, nil
}

// PurchaseOrderByKey is the order a form's key made, or ErrNotFound.
func PurchaseOrderByKey(ctx context.Context, q poReader, ws int, key string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `SELECT id FROM purchase_orders WHERE workspace_id = $1 AND request_key = $2`, ws, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("read order by key: %w", err)
	}
	return id, nil
}

// PurchaseOrdersOfForm returns the ids of the orders one form made: those
// whose key is the form's, a dash and anything after it.
func PurchaseOrdersOfForm(ctx context.Context, q poReader, ws int, key string) ([]int64, error) {
	if !validReceiptKey(key) {
		return nil, nil
	}
	rows, err := q.Query(ctx, `SELECT id FROM purchase_orders WHERE workspace_id = $1 AND starts_with(request_key, $2 || '-') ORDER BY id`, ws, key)
	if err != nil {
		return nil, fmt.Errorf("read orders by form: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// ListPurchaseOrders returns the business's orders, newest first. A
// supplierID above zero keeps one supplier's.
func ListPurchaseOrders(ctx context.Context, q poReader, ws int, supplierID int64, limit int) ([]PurchaseOrder, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := q.Query(ctx, `
		SELECT id FROM purchase_orders WHERE workspace_id = $1 AND ($2::bigint = 0 OR supplier_id = $2)
		ORDER BY id DESC LIMIT $3`, ws, supplierID, limit)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	out := make([]PurchaseOrder, 0, len(ids))
	for _, id := range ids {
		o, err := GetPurchaseOrder(ctx, q, ws, id)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// lockOrderStatus locks an order and returns its status.
func lockOrderStatus(ctx context.Context, tx pgx.Tx, ws int, id int64) (string, error) {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM purchase_orders WHERE workspace_id = $1 AND id = $2 FOR NO KEY UPDATE`, ws, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("lock order: %w", err)
	}
	return status, nil
}

// ApprovePurchaseOrder approves a draft so it can be sent and received.
// Owners and admins only. Approving an order already past draft changes
// nothing.
func ApprovePurchaseOrder(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, by domain.User) (PurchaseOrder, error) {
	return advancePO(ctx, pool, ws, id, by, POStatusDraft, POStatusApproved,
		`UPDATE purchase_orders SET status = 'approved', approved_by = $3, approved_at = NOW(), updated_at = NOW() WHERE workspace_id = $1 AND id = $2`,
		ws, id, by.ID)
}

// SendPurchaseOrder marks an approved order as sent to the supplier.
// Sending again changes nothing, so a retry never makes a second order.
func SendPurchaseOrder(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, by domain.User) (PurchaseOrder, error) {
	return advancePO(ctx, pool, ws, id, by, POStatusApproved, POStatusSent,
		`UPDATE purchase_orders SET status = 'sent', sent_at = NOW(), updated_at = NOW() WHERE workspace_id = $1 AND id = $2`,
		ws, id)
}

// advancePO moves an order from one status to the next. An order already
// at or past the target is returned unchanged; a cancelled order, or one
// that has not reached the starting status, is refused.
func advancePO(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, by domain.User, from, to, update string, args ...any) (PurchaseOrder, error) {
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return PurchaseOrder{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	status, err := lockOrderStatus(ctx, tx, ws, id)
	if err != nil {
		return PurchaseOrder{}, err
	}
	switch {
	case status == from:
		if _, err := tx.Exec(ctx, update, args...); err != nil {
			return PurchaseOrder{}, fmt.Errorf("update order: %w", err)
		}
	case status == POStatusCancelled:
		return PurchaseOrder{}, fmt.Errorf("%w: it is cancelled", ErrPOState)
	case poRank(status) >= poRank(to):
		// Already there, or further on: nothing to do.
	default:
		return PurchaseOrder{}, fmt.Errorf("%w: it is %s, not %s", ErrPOState, status, from)
	}
	o, err := GetPurchaseOrder(ctx, tx, ws, id)
	if err != nil {
		return PurchaseOrder{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PurchaseOrder{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

func poRank(status string) int {
	switch status {
	case POStatusDraft:
		return 0
	case POStatusApproved:
		return 1
	case POStatusSent:
		return 2
	case POStatusPartlyReceived:
		return 3
	case POStatusReceived:
		return 4
	}
	return -1
}

// CancelPurchaseOrder cancels what has not arrived. Units already received
// stay received: their receipts, stock movements and costs are untouched,
// and only the remainder of each line is cancelled. Cancelling a cancelled
// order changes nothing; a fully received order cannot be cancelled.
// Owners and admins only.
func CancelPurchaseOrder(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, by domain.User) (PurchaseOrder, error) {
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return PurchaseOrder{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	status, err := lockOrderStatus(ctx, tx, ws, id)
	if err != nil {
		return PurchaseOrder{}, err
	}
	switch status {
	case POStatusCancelled:
	case POStatusReceived:
		return PurchaseOrder{}, fmt.Errorf("%w: it is already fully received", ErrPOState)
	default:
		if _, err := tx.Exec(ctx, `
			UPDATE purchase_order_lines SET cancelled_units = ordered_units - received_units
			WHERE workspace_id = $1 AND po_id = $2`, ws, id); err != nil {
			return PurchaseOrder{}, fmt.Errorf("cancel remainder: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE purchase_orders SET status = 'cancelled', cancelled_at = NOW(), updated_at = NOW()
			WHERE workspace_id = $1 AND id = $2`, ws, id); err != nil {
			return PurchaseOrder{}, fmt.Errorf("cancel order: %w", err)
		}
	}
	o, err := GetPurchaseOrder(ctx, tx, ws, id)
	if err != nil {
		return PurchaseOrder{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PurchaseOrder{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

// ---- Receiving ----

// POReceiveLine is one line of a delivery: how many of an order line arrived,
// and optionally the cost of one actually charged when it differs from the
// order's. Both are in the line's own unit: whole cases, and the cost of a
// case, on a line ordered by the case.
type POReceiveLine struct {
	LineID        int64
	Units         int
	UnitCostCents *int64
}

// POReceiveInput is a delivery against an order. Key is the form's one-time
// key (16 to 40 letters, digits, - or _): submitting it twice receives once.
type POReceiveInput struct {
	Lines     []POReceiveLine
	VendorRef string // the supplier's packing slip or delivery reference
	Note      string
	Key       string
}

// POReceiveResult is what a delivery did.
type POReceiveResult struct {
	Order    PurchaseOrder
	Receipts []Receipt
	// Duplicate is set when the whole delivery had already been received.
	Duplicate bool
}

func poLineKey(key string, lineID int64) string { return fmt.Sprintf("%s-L%d", key, lineID) }

// ReceivePurchaseOrder receives a delivery against an approved or sent
// order. Any member of the business can receive; each line must be a line
// of this order and cannot exceed what is still outstanding on it, so
// over-receiving is refused whole and a partial delivery leaves the rest
// outstanding. Stock, the averaged cost, the stock movement and the order
// line's received count change in one transaction. Orders are locked while
// they receive, so two deliveries at once cannot pass the ordered quantity.
func ReceivePurchaseOrder(ctx context.Context, pool *pgxpool.Pool, ws int, poID int64, in POReceiveInput, by domain.User) (POReceiveResult, error) {
	in.VendorRef = strings.Join(strings.Fields(in.VendorRef), " ")
	in.Note = strings.TrimSpace(in.Note)
	switch {
	case !validReceiptKey(in.Key) || len(in.Key) > maxPOReceiveID:
		return POReceiveResult{}, ErrReceiptKey
	case len(in.Lines) == 0 || len(in.Lines) > maxPOLines:
		return POReceiveResult{}, ErrReceiptQuantity
	case utf8.RuneCountInString(in.VendorRef) > 60 || utf8.RuneCountInString(in.Note) > 500:
		return POReceiveResult{}, ErrReceiptText
	}
	seen := map[int64]bool{}
	for _, l := range in.Lines {
		switch {
		case l.LineID <= 0 || seen[l.LineID]:
			return POReceiveResult{}, ErrPOReceiveLine
		case l.Units <= 0 || l.Units > MaxReceiptUnits:
			return POReceiveResult{}, ErrReceiptQuantity
		case l.UnitCostCents != nil && (*l.UnitCostCents < 0 || *l.UnitCostCents > maxCents):
			return POReceiveResult{}, ErrReceiptCost
		}
		seen[l.LineID] = true
	}
	if err := requireMember(ctx, pool, ws, by.ID); err != nil {
		return POReceiveResult{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return POReceiveResult{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	status, err := lockOrderStatus(ctx, tx, ws, poID)
	if err != nil {
		return POReceiveResult{}, err
	}
	var number int
	if err := tx.QueryRow(ctx, `SELECT number FROM purchase_orders WHERE workspace_id = $1 AND id = $2`, ws, poID).Scan(&number); err != nil {
		return POReceiveResult{}, fmt.Errorf("read order number: %w", err)
	}
	type lineState struct {
		product, ordered, received, cancelled, pack int
		cost                                        int64
	}
	rows, err := tx.Query(ctx, `
		SELECT id, product_id, ordered_units, received_units, cancelled_units, unit_cost_cents, pack_units
		FROM purchase_order_lines WHERE workspace_id = $1 AND po_id = $2 ORDER BY id FOR NO KEY UPDATE`, ws, poID)
	if err != nil {
		return POReceiveResult{}, fmt.Errorf("lock order lines: %w", err)
	}
	lines := map[int64]lineState{}
	var lineIDs []int64
	for rows.Next() {
		var id int64
		var s lineState
		if err := rows.Scan(&id, &s.product, &s.ordered, &s.received, &s.cancelled, &s.cost, &s.pack); err != nil {
			rows.Close()
			return POReceiveResult{}, fmt.Errorf("read order line: %w", err)
		}
		lines[id] = s
		lineIDs = append(lineIDs, id)
	}
	if err := rows.Err(); err != nil {
		return POReceiveResult{}, fmt.Errorf("read order lines: %w", err)
	}
	for _, l := range in.Lines {
		if _, ok := lines[l.LineID]; !ok {
			return POReceiveResult{}, ErrPOReceiveLine
		}
	}

	// Lines of this submission that an earlier submission with the same key
	// already received are replayed, not received again.
	keys := make([]string, 0, len(in.Lines))
	for _, l := range in.Lines {
		keys = append(keys, poLineKey(in.Key, l.LineID))
	}
	done := map[string]bool{}
	krows, err := tx.Query(ctx, `
		SELECT request_key FROM stock_receipts
		WHERE workspace_id = $1 AND request_key = ANY($2::text[]) AND po_line_id = ANY($3::bigint[])`, ws, keys, lineIDs)
	if err != nil {
		return POReceiveResult{}, fmt.Errorf("read prior receipts: %w", err)
	}
	for krows.Next() {
		var k string
		if err := krows.Scan(&k); err != nil {
			krows.Close()
			return POReceiveResult{}, fmt.Errorf("read prior receipt: %w", err)
		}
		done[k] = true
	}
	if err := krows.Err(); err != nil {
		return POReceiveResult{}, fmt.Errorf("read prior receipts: %w", err)
	}

	if len(done) < len(in.Lines) {
		switch status {
		case POStatusApproved, POStatusSent, POStatusPartlyReceived:
		case POStatusDraft:
			return POReceiveResult{}, fmt.Errorf("%w: approve the order before receiving against it", ErrPOState)
		default:
			return POReceiveResult{}, fmt.Errorf("%w: it is %s", ErrPOState, status)
		}
	}
	for _, l := range in.Lines {
		if done[poLineKey(in.Key, l.LineID)] {
			continue
		}
		s := lines[l.LineID]
		if out := s.ordered - s.received - s.cancelled; l.Units > out {
			return POReceiveResult{}, fmt.Errorf("%w: %d arrived, %d outstanding", ErrOverReceipt, l.Units, out)
		}
	}

	res := POReceiveResult{}
	label := fmt.Sprintf("PO-%04d", number)
	ref := label
	if in.VendorRef != "" {
		ref += " " + in.VendorRef
	}
	for _, l := range in.Lines {
		key := poLineKey(in.Key, l.LineID)
		if done[key] {
			rc, err := receiptBy(ctx, tx, ws, `r.request_key = $2`, key)
			if err != nil {
				return POReceiveResult{}, err
			}
			rc.Duplicate = true
			res.Receipts = append(res.Receipts, rc)
			continue
		}
		s := lines[l.LineID]
		cost := s.cost
		if l.UnitCostCents != nil {
			cost = *l.UnitCostCents
		}
		delivery := ReceiptInput{Packs: l.Units, PackCostCents: &cost, VendorRef: ref, Note: in.Note, Key: key}
		if s.pack > 1 {
			delivery.PackUnits = s.pack
		}
		rc, err := ReceiveStockTx(ctx, tx, ws, s.product, delivery, by)
		if errors.Is(err, errReceiptRace) {
			return POReceiveResult{}, ErrReceiptKeyUsed
		}
		if err != nil {
			return POReceiveResult{}, err
		}
		if rc.Duplicate {
			// The key was already used outside this order's lines.
			return POReceiveResult{}, ErrReceiptKeyUsed
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_receipts SET po_line_id = $3 WHERE workspace_id = $1 AND id = $2`, ws, rc.ID, l.LineID); err != nil {
			return POReceiveResult{}, fmt.Errorf("link receipt to order line: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE purchase_order_lines SET received_units = received_units + $3 WHERE workspace_id = $1 AND id = $2`,
			ws, l.LineID, l.Units); err != nil {
			if poCheckViolation(err) {
				return POReceiveResult{}, ErrOverReceipt
			}
			return POReceiveResult{}, fmt.Errorf("count received units: %w", err)
		}
		res.Receipts = append(res.Receipts, rc)
	}
	if len(done) == len(in.Lines) {
		res.Duplicate = true
	} else {
		var complete bool
		if err := tx.QueryRow(ctx, `
			SELECT bool_and(received_units + cancelled_units = ordered_units)
			FROM purchase_order_lines WHERE workspace_id = $1 AND po_id = $2`, ws, poID).Scan(&complete); err != nil {
			return POReceiveResult{}, fmt.Errorf("check order complete: %w", err)
		}
		next := POStatusPartlyReceived
		if complete {
			next = POStatusReceived
		}
		if _, err := tx.Exec(ctx, `UPDATE purchase_orders SET status = $3, updated_at = NOW() WHERE workspace_id = $1 AND id = $2`, ws, poID, next); err != nil {
			return POReceiveResult{}, fmt.Errorf("update order status: %w", err)
		}
	}
	if res.Order, err = GetPurchaseOrder(ctx, tx, ws, poID); err != nil {
		return POReceiveResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return POReceiveResult{}, fmt.Errorf("commit: %w", err)
	}
	return res, nil
}

// ---- Supplier bills and reconciliation ----

// POBillInput is a supplier's bill for an order. Key makes recording it
// twice record it once; InvoiceRef (the supplier's invoice number) can be
// recorded once per supplier.
//
// A bill above the value received on the order, counting earlier bills, is
// refused with ErrBillExceedsReceived: the business does not owe for goods
// that have not arrived. A manager can accept a bill-first delivery with
// AcceptAhead and a reason; the excess is recorded on the bill. Tax the
// business claims back is not value received, so it is left out of this.
type POBillInput struct {
	Cents       int64
	InvoiceRef  string
	On          time.Time // the business date; zero means the business's today
	Key         string
	AcceptAhead bool
	AheadReason string
	// TaxCents is the tax inside Cents as printed on the bill (#1538), nil
	// when none was entered. TaxTreatment is the setting the person entering
	// the bill was shown, "" for unset; if the business has another by now,
	// the bill is refused with ErrBillTaxChanged.
	TaxCents     *int64
	TaxTreatment string
	// Now is the clock used when On is zero; zero means time.Now().
	Now time.Time
	// OnlyBill refuses the bill with ErrPurchaseBilled when the order already
	// has another one: a purchase form's bill is the whole delivery's (#1733).
	OnlyBill bool
}

// POBill is a recorded supplier bill.
type POBill struct {
	ID         int64
	POID       int64
	BillKey    string
	InvoiceRef string
	Cents      int64
	BilledOn   time.Time
	// AheadCents is the part of the bill beyond what had been received when
	// it was accepted; zero for an ordinary bill.
	AheadCents int64
	// TaxCents is the tax inside Cents, nil when none was entered, and
	// TaxTreatment how it was posted: a domain.PurchaseTax constant.
	TaxCents     *int64
	TaxTreatment string
	Duplicate    bool
}

// RecoverableCents is the part of the bill that is tax claimed back.
func (b POBill) RecoverableCents() int64 {
	if b.TaxCents == nil {
		return 0
	}
	return domain.RecoverableTax(b.TaxTreatment, *b.TaxCents)
}

// billCostSQL is what a purchase_order_bills row b cost the business: its
// total less the tax claimed back.
const billCostSQL = `(b.cents - CASE WHEN b.tax_treatment = 'recoverable' THEN COALESCE(b.tax_cents, 0) ELSE 0 END)`

// RecordSupplierBill records what a supplier charged for an order: it posts
// one unpaid bill to accounts payable (debit inventory, credit payables)
// through the books' receipt path, and links it to the order. Tax the
// business claims back goes to its own account instead of inventory; any
// other tax is part of the inventory debit, once. Drafts cannot
// be billed. Owners and admins only. Reusing the key, or the supplier's
// invoice number, never posts a second time.
func RecordSupplierBill(ctx context.Context, pool *pgxpool.Pool, ws int, poID int64, in POBillInput, by domain.User) (POBill, error) {
	in.InvoiceRef = strings.Join(strings.Fields(in.InvoiceRef), " ")
	in.AheadReason = strings.Join(strings.Fields(in.AheadReason), " ")
	switch {
	case !validReceiptKey(in.Key):
		return POBill{}, ErrPOKey
	case in.Cents <= 0 || in.Cents > maxCents:
		return POBill{}, ErrBillAmount
	case in.TaxCents != nil && (*in.TaxCents < 0 || *in.TaxCents > in.Cents):
		return POBill{}, ErrBillTax
	case utf8.RuneCountInString(in.InvoiceRef) > 80 || utf8.RuneCountInString(in.AheadReason) > 200:
		return POBill{}, ErrPOText
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return POBill{}, err
	}
	day := in.On
	if day.IsZero() {
		var err error
		if day, err = businessDay(ctx, pool, ws, in.Now); err != nil {
			return POBill{}, err
		}
	}
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return POBill{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var status string
	var supplierID int64
	var number int
	err = tx.QueryRow(ctx, `SELECT status, supplier_id, number FROM purchase_orders WHERE workspace_id = $1 AND id = $2`, ws, poID).Scan(&status, &supplierID, &number)
	if errors.Is(err, pgx.ErrNoRows) {
		return POBill{}, ErrNotFound
	}
	if err != nil {
		return POBill{}, fmt.Errorf("read order: %w", err)
	}
	if status == POStatusDraft {
		return POBill{}, fmt.Errorf("%w: approve the order before recording a bill", ErrPOState)
	}
	// One bill is recorded at a time per supplier, so the invoice number check
	// and the posting cannot interleave with another submission.
	var vendor string
	if err := tx.QueryRow(ctx, `SELECT name FROM suppliers WHERE workspace_id = $1 AND id = $2 FOR NO KEY UPDATE`, ws, supplierID).Scan(&vendor); err != nil {
		return POBill{}, fmt.Errorf("lock supplier: %w", err)
	}
	if prior, err := billByKey(ctx, tx, ws, in.Key); err == nil {
		if prior.POID != poID {
			return POBill{}, ErrBillKeyUsed
		}
		prior.Duplicate = true
		return prior, nil
	} else if !errors.Is(err, ErrNotFound) {
		return POBill{}, err
	}
	if in.OnlyBill {
		// Every bill on the order waits for the supplier's row above, so none
		// can be added between this look and the insert below.
		var billed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2)`, ws, poID).Scan(&billed); err != nil {
			return POBill{}, fmt.Errorf("read bills: %w", err)
		}
		if billed {
			return POBill{}, ErrPurchaseBilled
		}
	}
	if in.InvoiceRef != "" {
		var one int
		err := tx.QueryRow(ctx, `
			SELECT 1 FROM purchase_order_bills
			WHERE workspace_id = $1 AND supplier_id = $2 AND lower(btrim(invoice_ref)) = lower($3)`, ws, supplierID, in.InvoiceRef).Scan(&one)
		if err == nil {
			return POBill{}, ErrSupplierInvoiceUsed
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return POBill{}, fmt.Errorf("check invoice: %w", err)
		}
	}
	if in.TaxTreatment == "" {
		in.TaxTreatment = domain.PurchaseTaxUnset
	}
	var treatment string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE((SELECT purchase_tax FROM business_finance_settings WHERE workspace_id = $1), 'unset')`, ws).Scan(&treatment); err != nil {
		return POBill{}, fmt.Errorf("read tax setting: %w", err)
	}
	if treatment != in.TaxTreatment || treatment == domain.PurchaseTaxUnset && in.TaxCents != nil {
		return POBill{}, ErrBillTaxChanged
	}
	b := POBill{POID: poID, InvoiceRef: in.InvoiceRef, Cents: in.Cents, BilledOn: day, TaxCents: in.TaxCents, TaxTreatment: treatment}
	recoverable := b.RecoverableCents()
	goods := in.Cents - recoverable
	// A business that has not posted to these accounts yet has no row for
	// them: create what a bill needs, as POS journals do, never overwriting
	// an account the business already has.
	for _, a := range accounting.StarterCatalog() {
		if a.Code != accounting.CodeInventory && a.Code != accounting.CodeAccountsPayable {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (workspace_id, code) DO NOTHING`,
			ws, a.Code, a.Name, a.Group, a.NormalSide); err != nil {
			return POBill{}, fmt.Errorf("ensure account %s: %w", a.Code, err)
		}
	}
	// Do not owe for goods that have not arrived: the bill, with what was
	// billed before, cannot pass the value received unless a manager accepts
	// it on purpose with a reason.
	rec, err := ReconcilePurchaseOrder(ctx, tx, ws, poID)
	if err != nil {
		return POBill{}, err
	}
	var ahead int64
	if excess := rec.BilledCostCents + goods - rec.ReceivedCents; excess > 0 && goods > 0 {
		if !in.AcceptAhead {
			var code string
			if err := tx.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1`, ws).Scan(&code); err != nil {
				return POBill{}, fmt.Errorf("read currency: %w", err)
			}
			money := currency.For(code).Plain
			return POBill{}, fmt.Errorf("%w: %s received, %s already billed, this bill is %s",
				ErrBillExceedsReceived, money(rec.ReceivedCents), money(rec.BilledCostCents), money(goods))
		}
		if in.AheadReason == "" {
			return POBill{}, ErrBillAheadReason
		}
		ahead = min(excess, goods)
	}
	var inventory int64
	err = tx.QueryRow(ctx, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = $2 AND active`, ws, accounting.CodeInventory).Scan(&inventory)
	if errors.Is(err, pgx.ErrNoRows) {
		return POBill{}, ErrNoInventoryAccount
	}
	if err != nil {
		return POBill{}, fmt.Errorf("read inventory account: %w", err)
	}
	billKey := fmt.Sprintf("po-bill-%d-%s", poID, in.Key)
	label := fmt.Sprintf("PO-%04d", number)
	memo := label
	if in.InvoiceRef != "" {
		memo += " invoice " + in.InvoiceRef
	}
	var splits []accounting.Split
	if goods > 0 {
		splits = append(splits, accounting.Split{AccountID: inventory, Cents: goods, Memo: memo})
	}
	if recoverable > 0 {
		ids, err := resolveLedgerAccounts(ctx, tx, ws, starterAccounts(accounting.CodeRecoverableTax))
		if errors.Is(err, pgx.ErrNoRows) {
			return POBill{}, ErrBillTaxAccount
		}
		if err != nil {
			return POBill{}, err
		}
		splits = append(splits, accounting.Split{AccountID: ids[accounting.CodeRecoverableTax], Cents: recoverable, Memo: memo + " tax"})
	}
	// The journal posts inside this transaction (the books take it as their
	// db), so it and its link to the order commit or roll back together and
	// no second connection is held while this one waits. Posting is also
	// idempotent on its key.
	if _, err := accounting.PostReceipt(ctx, tx, accounting.Receipt{
		WorkspaceID: int64(ws), Key: billKey, Date: day, Vendor: vendor, TotalCents: in.Cents,
		Splits: splits,
	}, int64(by.ID)); err != nil {
		if errors.Is(err, accounting.ErrNotApprover) {
			return POBill{}, ErrNotManager
		}
		if errors.Is(err, accounting.ErrAccount) {
			return POBill{}, ErrNoInventoryAccount
		}
		if errors.Is(err, accounting.ErrPeriodClosed) {
			return POBill{}, ErrBillPeriodClosed
		}
		return POBill{}, fmt.Errorf("post bill: %w", err)
	}
	b.BillKey, b.AheadCents = billKey, ahead
	reason := ""
	if ahead > 0 {
		reason = in.AheadReason
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO purchase_order_bills (workspace_id, po_id, supplier_id, bill_key, invoice_ref, cents, billed_on, ahead_cents, ahead_reason, request_key, created_by, tax_cents, tax_treatment)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
		ws, poID, supplierID, billKey, in.InvoiceRef, in.Cents, day, ahead, reason, in.Key, nullIfZero(by.ID), in.TaxCents, treatment).Scan(&b.ID)
	if poUnique(err) {
		return POBill{}, ErrSupplierInvoiceUsed
	}
	if err != nil {
		return POBill{}, fmt.Errorf("link bill to order: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return POBill{}, fmt.Errorf("commit: %w", err)
	}
	return b, nil
}

func billByKey(ctx context.Context, q querier, ws int, key string) (POBill, error) {
	var b POBill
	err := q.QueryRow(ctx, `
		SELECT id, po_id, bill_key, invoice_ref, cents, billed_on, ahead_cents, tax_cents, tax_treatment FROM purchase_order_bills
		WHERE workspace_id = $1 AND request_key = $2`, ws, key).Scan(&b.ID, &b.POID, &b.BillKey, &b.InvoiceRef, &b.Cents, &b.BilledOn, &b.AheadCents, &b.TaxCents, &b.TaxTreatment)
	if errors.Is(err, pgx.ErrNoRows) {
		return POBill{}, ErrNotFound
	}
	if err != nil {
		return POBill{}, fmt.Errorf("read bill: %w", err)
	}
	return b, nil
}

// POReconciliation compares one order's units and dollars. The units are
// stock units, which lines of cases and of single units add up in.
// ReceivedCents is what the receipts actually cost, not what the order said.
type POReconciliation struct {
	OrderedUnits     int
	ReceivedUnits    int
	CancelledUnits   int
	OutstandingUnits int
	OrderedCents     int64
	ReceivedCents    int64
	BilledCents      int64
	// BilledCostCents is BilledCents less the tax claimed back.
	BilledCostCents int64
	// BilledTaxCents is the tax entered on the bills, claimed back or not.
	BilledTaxCents int64
	// UnbilledCents is received less the billed cost: positive when goods have
	// arrived that the supplier has not billed; negative when billed ahead.
	UnbilledCents int64
}

// ReconcilePurchaseOrder reads the order's units, receipt costs and bills.
func ReconcilePurchaseOrder(ctx context.Context, q poReader, ws int, poID int64) (POReconciliation, error) {
	var r POReconciliation
	var one int
	if err := q.QueryRow(ctx, `SELECT 1 FROM purchase_orders WHERE workspace_id = $1 AND id = $2`, ws, poID).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	} else if err != nil {
		return r, fmt.Errorf("read order: %w", err)
	}
	err := q.QueryRow(ctx, `
		SELECT COALESCE(SUM(ordered_units * pack_units), 0)::int, COALESCE(SUM(received_units * pack_units), 0)::int, COALESCE(SUM(cancelled_units * pack_units), 0)::int,
		       COALESCE(SUM(ordered_units::bigint * unit_cost_cents), 0)::bigint
		FROM purchase_order_lines WHERE workspace_id = $1 AND po_id = $2`, ws, poID).Scan(
		&r.OrderedUnits, &r.ReceivedUnits, &r.CancelledUnits, &r.OrderedCents)
	if err != nil {
		return r, fmt.Errorf("sum order lines: %w", err)
	}
	r.OutstandingUnits = r.OrderedUnits - r.ReceivedUnits - r.CancelledUnits
	err = q.QueryRow(ctx, `
		SELECT COALESCE(SUM((r.pack_cost * 100)::bigint * r.packs), 0)::bigint
		FROM stock_receipts r
		JOIN purchase_order_lines l ON l.workspace_id = r.workspace_id AND l.id = r.po_line_id
		WHERE l.workspace_id = $1 AND l.po_id = $2`, ws, poID).Scan(&r.ReceivedCents)
	if err != nil {
		return r, fmt.Errorf("sum receipts: %w", err)
	}
	err = q.QueryRow(ctx, `
		SELECT COALESCE(SUM(b.cents), 0)::bigint, COALESCE(SUM(`+billCostSQL+`), 0)::bigint, COALESCE(SUM(b.tax_cents), 0)::bigint
		FROM purchase_order_bills b WHERE b.workspace_id = $1 AND b.po_id = $2`, ws, poID).Scan(&r.BilledCents, &r.BilledCostCents, &r.BilledTaxCents)
	if err != nil {
		return r, fmt.Errorf("sum bills: %w", err)
	}
	r.UnbilledCents = r.ReceivedCents - r.BilledCostCents
	return r, nil
}

// SupplierBalance is what one supplier's orders add up to.
type SupplierBalance struct {
	// OnOrderCents is the cost of what is still expected on approved or sent
	// orders. It is not owed.
	OnOrderCents int64
	// ReceivedCents is what delivered goods cost; BilledCents is what the
	// supplier has billed, recorded through RecordSupplierBill.
	ReceivedCents int64
	BilledCents   int64
	// UnbilledReceivedCents is received less billed, leaving out billed tax
	// that is claimed back.
	UnbilledReceivedCents int64
	// OwedCents is what is still unpaid on the billed amounts, from the
	// books' open bills; SettledCents is billed less owed (paid or credited).
	OwedCents    int64
	SettledCents int64
}

// SupplierBalanceFor adds up one supplier's orders, receipts and bills, and
// reads what is still owed from the books' accounts payable.
func SupplierBalanceFor(ctx context.Context, pool *pgxpool.Pool, ws int, supplierID int64) (SupplierBalance, error) {
	var b SupplierBalance
	var one int
	if err := pool.QueryRow(ctx, `SELECT 1 FROM suppliers WHERE workspace_id = $1 AND id = $2`, ws, supplierID).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	} else if err != nil {
		return b, fmt.Errorf("read supplier: %w", err)
	}
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM((l.ordered_units - l.received_units - l.cancelled_units)::bigint * l.unit_cost_cents), 0)::bigint
		FROM purchase_order_lines l
		JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
		WHERE o.workspace_id = $1 AND o.supplier_id = $2 AND o.status IN ('approved', 'sent', 'partly_received')`,
		ws, supplierID).Scan(&b.OnOrderCents)
	if err != nil {
		return b, fmt.Errorf("sum on order: %w", err)
	}
	err = pool.QueryRow(ctx, `
		SELECT COALESCE(SUM((r.pack_cost * 100)::bigint * r.packs), 0)::bigint
		FROM stock_receipts r
		JOIN purchase_order_lines l ON l.workspace_id = r.workspace_id AND l.id = r.po_line_id
		JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
		WHERE o.workspace_id = $1 AND o.supplier_id = $2`, ws, supplierID).Scan(&b.ReceivedCents)
	if err != nil {
		return b, fmt.Errorf("sum receipts: %w", err)
	}
	rows, err := pool.Query(ctx, `SELECT b.bill_key, b.cents, `+billCostSQL+` FROM purchase_order_bills b WHERE b.workspace_id = $1 AND b.supplier_id = $2`, ws, supplierID)
	if err != nil {
		return b, fmt.Errorf("read bills: %w", err)
	}
	bills := map[string]int64{}
	var billedCost int64
	for rows.Next() {
		var k string
		var c, cost int64
		if err := rows.Scan(&k, &c, &cost); err != nil {
			rows.Close()
			return b, fmt.Errorf("read bill: %w", err)
		}
		bills[k] = c
		b.BilledCents += c
		billedCost += cost
	}
	if err := rows.Err(); err != nil {
		return b, fmt.Errorf("read bills: %w", err)
	}
	asOf, err := openBillsAsOf(ctx, pool, ws)
	if err != nil {
		return b, err
	}
	open, err := accounting.OpenBills(ctx, pool, int64(ws), asOf)
	if err != nil {
		return b, fmt.Errorf("read open bills: %w", err)
	}
	for _, ob := range open {
		if _, ok := bills[ob.Key]; ok {
			b.OwedCents += ob.OpenCents
		}
	}
	b.UnbilledReceivedCents = b.ReceivedCents - billedCost
	b.SettledCents = b.BilledCents - b.OwedCents
	return b, nil
}

// ---- Reorder recommendations ----

// ReorderSuggestion is a product at or under its reorder level once what is
// already on order is counted.
type ReorderSuggestion struct {
	ProductID int
	SKU       string
	Name      string
	Stock     int
	Level     int
	// OnOrder is stock units still expected on approved, sent or partly received orders.
	OnOrder int
	// Units is the suggested order: enough to reach twice the reorder level
	// (the standard default until a target is set), and at least one.
	Units         int
	UnitCostCents int64
}

// ReorderSuggestions lists active products whose stock plus units on order is
// at or under their reorder level, most urgent first. It is the dashboard's
// low-stock rule (a level above zero, stock at or under it) with open orders
// counted, so a product already ordered is not suggested twice. A product
// nobody has counted yet is not suggested: how many to buy is unknown.
func ReorderSuggestions(ctx context.Context, q poReader, ws int) ([]ReorderSuggestion, error) {
	rows, err := q.Query(ctx, `
		SELECT p.id, p.sku, p.name, p.stock_quantity, p.reorder_level, COALESCE(o.units, 0)::int, round(p.cost * 100)::bigint
		FROM products p
		LEFT JOIN LATERAL (
			SELECT SUM(`+poStockOutstandingSQL+`) AS units
			FROM purchase_order_lines l
			JOIN purchase_orders po ON po.workspace_id = l.workspace_id AND po.id = l.po_id
			WHERE l.workspace_id = p.workspace_id AND l.product_id = p.id
			  AND po.status IN ('approved', 'sent', 'partly_received')) o ON true
		WHERE p.workspace_id = $1 AND p.status = 'active' AND p.reorder_level > 0
		  AND p.stock_quantity + COALESCE(o.units, 0) <= p.reorder_level
		  AND NOT `+neverCounted("$1")+`
		ORDER BY p.stock_quantity::float8 / p.reorder_level, lower(p.name), p.id`, ws)
	if err != nil {
		return nil, fmt.Errorf("reorder suggestions: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReorderSuggestion, error) {
		var s ReorderSuggestion
		err := r.Scan(&s.ProductID, &s.SKU, &s.Name, &s.Stock, &s.Level, &s.OnOrder, &s.UnitCostCents)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("reorder suggestions: %w", err)
	}
	for i := range out {
		s := &out[i]
		s.Units = 2*s.Level - s.Stock - s.OnOrder
		if s.Units < 1 {
			s.Units = 1
		}
	}
	return out, nil
}

// CreateDraftFromReorder makes a draft order for a supplier from the reorder
// suggestions, at each product's recorded cost. productIDs limits it to
// those products; empty means every suggestion. Nothing is ordered until the
// draft is approved. Owners and admins only.
func CreateDraftFromReorder(ctx context.Context, pool *pgxpool.Pool, ws int, supplierID int64, productIDs []int, key string, by domain.User) (PurchaseOrder, error) {
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return PurchaseOrder{}, err
	}
	suggestions, err := ReorderSuggestions(ctx, pool, ws)
	if err != nil {
		return PurchaseOrder{}, err
	}
	want := map[int]bool{}
	for _, id := range productIDs {
		want[id] = true
	}
	var lines []POLineInput
	for _, s := range suggestions {
		if len(want) > 0 && !want[s.ProductID] {
			continue
		}
		lines = append(lines, POLineInput{ProductID: s.ProductID, Units: s.Units, UnitCostCents: s.UnitCostCents})
	}
	if len(lines) == 0 {
		return PurchaseOrder{}, ErrNoReorder
	}
	return CreatePurchaseOrder(ctx, pool, ws, PurchaseOrderInput{
		SupplierID: supplierID, Lines: lines, Note: "From the reorder list", Key: key,
	}, by)
}
