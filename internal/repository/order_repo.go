package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrInsufficientStock is returned by OrderRepository.Create when a product
// does not have enough stock. Product is the product's name; Available is
// what is left.
type ErrInsufficientStock struct {
	Product   string
	Available int
	SoldOut   bool // a made-to-order product the owner took off sale for now
}

func (e *ErrInsufficientStock) Error() string {
	if e.SoldOut {
		return e.Product + " is sold out for now"
	}
	return fmt.Sprintf("only %d of %s in stock", e.Available, e.Product)
}

// ErrStatusChange is returned when an order's or invoice's status cannot
// change, e.g. because it is already final.
var ErrStatusChange = errors.New("status cannot change")

// ErrPickupHandoffRequired directs online fulfillment through the pickup workflow.
var ErrPickupHandoffRequired = errors.New("online pickups must be collected in the pickup queue")

// ErrPickupDeclineRequired means an online pickup order can only be
// cancelled by declining it under the pickup contract (#524, #760): an
// owner or admin, a stage that allows it, and a reason the customer sees.
// SetStatus changes nothing; use PickupWorkflowRepository.Transition.
var ErrPickupDeclineRequired = errors.New("online pickups are cancelled by declining them")

// ErrOrderInvoiced is returned when cancelling an order that has an
// invoice that is not void.
var ErrOrderInvoiced = errors.New("order has an invoice")

// ErrOrderInvoiceVoided is returned when fulfilling an open order whose
// only invoice was voided (#1662). An order has at most one invoice, so
// fulfilling it would hand the goods over with no sale in the books.
// SetStatus changes nothing: the owner cancels the order (its stock comes
// back) and places a new one, whose fulfilment issues its invoice.
var ErrOrderInvoiceVoided = errors.New("the order's invoice was voided")

// ErrAlreadyPlaced is returned by Create and CreateSale when an order with
// the same client token was already placed: the form was submitted twice.
// ID is that order.
type ErrAlreadyPlaced struct{ ID int }

func (e *ErrAlreadyPlaced) Error() string { return fmt.Sprintf("order %d was already placed", e.ID) }

// ErrKeyClosed is returned by Create and CreateSale when the order's client
// token was used up without placing it: the sale was parked or started over
// (#1391).
var ErrKeyClosed = errors.New("the sale was parked or started over")

// ErrTooManyKeys is returned by CloseKey to someone who has used up
// maxClosedKeys keys in the last hour.
var ErrTooManyKeys = errors.New("too many sales started over")

const maxClosedKeys = 60

// ErrPaymentTotal is returned by CreateSale when the payments do not add up
// to the order's total (for example because a price changed). Total is the
// order's total as priced now, in the business's Currency.
type ErrPaymentTotal struct {
	Total    float64
	Currency string
}

func (e *ErrPaymentTotal) Error() string { return fmt.Sprintf("payments must add up to %.2f", e.Total) }

// ErrSaleDateNotToday is returned by CreateSale when the order date is not
// the sale's business date (the day it is charged, which dates its invoice,
// payments and journal). A charged sale cannot be back-dated or post-dated.
// Today is that business date.
type ErrSaleDateNotToday struct{ Today, Got time.Time }

func (e *ErrSaleDateNotToday) Error() string {
	return fmt.Sprintf("a charged sale must be dated %s, not %s", e.Today.Format(time.DateOnly), e.Got.Format(time.DateOnly))
}

// OrderPage asks for the newest Limit orders numbered below Before (0 for
// the newest of all).
type OrderPage struct {
	Before, Limit int
	PickupOnly    bool // only open online pickup orders
	// OpenLimit adds up to this many older open orders to the first page, so
	// work still to do is seen without paging back to it.
	OpenLimit int
	// Include adds the workspace's order with this ID, however old it is.
	Include int
}

// OrderPageResult is a page of orders. Older is the Before of the next page,
// or 0 when there are no older orders.
type OrderPageResult struct {
	Orders []domain.Order
	Older  int
}

type OrderRepository interface {
	ReverseSale(context.Context, int, int, domain.User, domain.SaleReversal) (domain.SaleReversal, error)

	// Create stores the order and its items and takes the quantities out
	// of stock, all in one transaction. It assigns the next order number,
	// prices the order (catalog prices, the items' and order's discounts,
	// and the workspace's sales tax unless o.TaxExempt) and, when
	// o.WalkIn, sells to the workspace's walk-in customer (created on
	// first use). ErrNotFound if the customer or a product is not in the
	// workspace (or the product is inactive); *ErrInsufficientStock if
	// stock is short; *domain.PriceError for a discount that is too big;
	// *ErrAlreadyPlaced for a repeated client token.
	Create(ctx context.Context, o domain.Order) (domain.Order, error)

	// CreateSale places the order as Create does and, in the same
	// transaction, issues its invoice (dated issue, due the same day),
	// records the payments, which must add up to the total exactly
	// (*ErrPaymentTotal), and marks the order fulfilled. Nothing is saved
	// unless all of it is. The order date must be issue's date, or
	// *ErrSaleDateNotToday: a charged sale is never back-dated.
	CreateSale(ctx context.Context, o domain.Order, payments []domain.InvoicePayment, recordedBy int, issue time.Time) (domain.Order, error)

	// Get returns one of the workspace's orders with its items, customer
	// name, invoice and payments. ErrNotFound for an unknown order.
	Get(ctx context.Context, workspaceID, orderID int) (domain.Order, error)

	// List returns a workspace's most recent orders (newest first), with
	// customer names and items.
	List(ctx context.Context, workspaceID, limit int) ([]domain.Order, error)
	// Page returns one page of a workspace's orders, newest first (#1488).
	Page(ctx context.Context, workspaceID int, q OrderPage) (OrderPageResult, error)

	// SetStatus moves an open order to fulfilled or cancelled. Cancelling
	// puts its quantities back into stock. Fulfilling an order that was
	// never invoiced issues its invoice, dated the business's today and due
	// in InvoiceTermsDays, so the sale reaches the books (#1662).
	// ErrNotFound for an unknown order; ErrStatusChange if the order is not
	// open; ErrOrderInvoiced when cancelling an order whose invoice is not
	// void; ErrOrderInvoiceVoided when fulfilling an order whose invoice was
	// voided; ErrPeriodClosed when the books are closed for today.
	SetStatus(ctx context.Context, workspaceID, orderID int, status string) error

	// PlacedWith returns the order placed with a client token, or 0.
	PlacedWith(ctx context.Context, workspaceID int, token string) (int, error)
	// KeyClosed reports whether a client token was used up without placing
	// an order, so it can't place one any more.
	KeyClosed(ctx context.Context, workspaceID int, token string) (bool, error)
	// CloseKey uses up a client token, so a request still on its way with it
	// is refused with ErrKeyClosed. It waits for one being recorded, and
	// returns that order's id (0 when there is none).
	CloseKey(ctx context.Context, workspaceID, by int, token string) (int, error)

	// Currency is the workspace's ISO currency code.
	Currency(ctx context.Context, workspaceID int) (string, error)
	// TaxRate is the workspace's sales tax rate in percent (0 for none).
	TaxRate(ctx context.Context, workspaceID int) (float64, error)
	// SaleTax is that rate and whether the workspace's prices include it,
	// as the next sale will be priced.
	SaleTax(ctx context.Context, workspaceID int) (domain.SaleTax, error)
	// TaxAsked reports whether the business still has to say what tax it
	// charges: its rate is 0 and nobody ever chose that.
	TaxAsked(ctx context.Context, workspaceID int) (bool, error)
	// SetTaxRate changes it (0 to domain.MaxSalesTaxRate) and records the
	// change, only while userID may change the financial settings;
	// otherwise ErrNotFound. FinanceRepository.Save changes the rest.
	SetTaxRate(ctx context.Context, workspaceID, userID int, rate float64) error
}

type orderRepository struct {
	repos *Repositories
}

func NewOrderRepository(r *Repositories) OrderRepository {
	return &orderRepository{repos: r}
}

func (r *orderRepository) Create(ctx context.Context, o domain.Order) (domain.Order, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.Order{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if o, err = createOrder(ctx, tx, o); err != nil {
		return domain.Order{}, err
	}
	// An order to be paid later posts no journal yet, so the books don't see
	// it, but sales reports count it on its date (#1490). Checked last: a
	// repeated submit still finds its order, and the workspace is locked first.
	if err := accounting.CheckPeriod(ctx, tx, int64(o.WorkspaceID), o.OrderDate); err != nil {
		return domain.Order{}, err
	}
	if err := noteCreatedIn(ctx, tx, "orders", o.ID); err != nil {
		return domain.Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

func (r *orderRepository) CreateSale(ctx context.Context, o domain.Order, payments []domain.InvoicePayment, recordedBy int, issue time.Time) (domain.Order, error) {
	// The invoice, tenders and journal take the issue date, so the order
	// must carry the same business date (#546).
	if o.OrderDate.Format(time.DateOnly) != issue.Format(time.DateOnly) {
		return domain.Order{}, &ErrSaleDateNotToday{Today: issue, Got: o.OrderDate}
	}
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Order{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// Before createOrder locks the workspace: draft, then membership, then
	// workspace, the order role changes lock in too.
	guard, err := lockSaleGuard(ctx, tx, o.WorkspaceID)
	if err != nil {
		return domain.Order{}, err
	}
	if o, err = createOrder(ctx, tx, o); err != nil {
		return domain.Order{}, err
	}

	// createOrder has serialized this sale with drawer closure.
	if err := checkDrawerDay(ctx, tx, o.WorkspaceID, issue); err != nil {
		return domain.Order{}, err
	}

	var paid int64
	for _, p := range payments {
		paid += domain.Cents(p.Amount)
	}
	if paid != domain.Cents(o.Total) {
		return domain.Order{}, &ErrPaymentTotal{Total: o.Total, Currency: o.Currency}
	}

	// The workspace row is locked by createOrder, which also serialises
	// invoice numbering.
	if err := tx.QueryRow(ctx, `
		INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status, seller_tax_number)
		SELECT $1, (SELECT COALESCE(MAX(number), 0) + 1 FROM invoices WHERE workspace_id = $1),
		       o.id, $3, $3, o.total, 'unpaid', (SELECT tax_number FROM workspaces WHERE id = $1)
		FROM orders o WHERE o.id = $2
		RETURNING id, number`,
		o.WorkspaceID, o.ID, issue,
	).Scan(&o.InvoiceID, &o.InvoiceNumber); err != nil {
		return domain.Order{}, fmt.Errorf("insert invoice: %w", err)
	}
	for _, p := range payments {
		if p.PaidOn.IsZero() {
			p.PaidOn = issue
		}
		if _, err := insertPayment(ctx, tx, o.WorkspaceID, o.InvoiceID, p, recordedBy, p.RecordedBy); err != nil {
			return domain.Order{}, err
		}
		p.InvoiceID = o.InvoiceID
		o.Payments = append(o.Payments, p)
	}
	if paid == 0 {
		// Nothing to pay (everything was discounted): the invoice is paid.
		if _, err := tx.Exec(ctx,
			`UPDATE invoices SET status = 'paid', paid_on = $2, updated_at = NOW() WHERE id = $1`, o.InvoiceID, issue); err != nil {
			return domain.Order{}, fmt.Errorf("settle invoice: %w", err)
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE orders SET status = $2, updated_at = NOW() WHERE id = $1`, o.ID, domain.OrderStatusFulfilled); err != nil {
		return domain.Order{}, fmt.Errorf("fulfil: %w", err)
	}
	o.Status = domain.OrderStatusFulfilled

	// The books record the sale in the same transaction: it commits with
	// the sale or not at all (#577).
	if err := postSale(ctx, tx, o.WorkspaceID, o.ID, issue, recordedBy); err != nil {
		return domain.Order{}, err
	}

	if paid > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type) VALUES ($1, 'first_paid_sale') ON CONFLICT DO NOTHING`, o.WorkspaceID); err != nil {
			return domain.Order{}, fmt.Errorf("record first paid sale: %w", err)
		}
	}
	if err := postSaleGuard(ctx, tx, guard, o); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

// walkInCustomer finds or creates the workspace's walk-in customer, inside
// tx (whose workspace row is already locked).
func walkInCustomer(ctx context.Context, tx pgx.Tx, workspaceID int) (int, error) {
	var id int
	err := tx.QueryRow(ctx,
		`SELECT id FROM customers WHERE workspace_id = $1 AND is_walk_in`, workspaceID).Scan(&id)
	if err == nil {
		// It may have been made inactive by hand; walk-in sales still work.
		_, err = tx.Exec(ctx, `UPDATE customers SET status = 'active', updated_at = NOW() WHERE id = $1 AND status <> 'active'`, id)
		return id, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("walk-in customer: %w", err)
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO customers (workspace_id, company, notes, status, is_walk_in)
		VALUES ($1, 'Walk-in customer', 'Sales to customers who did not give their details.', 'active', TRUE)
		RETURNING id`, workspaceID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create walk-in customer: %w", err)
	}
	return id, nil
}

// createOrder is Create inside tx.
func createOrder(ctx context.Context, tx pgx.Tx, o domain.Order) (domain.Order, error) {
	return createOrderWithChannel(ctx, tx, o, "")
}

// createOrderWithChannel uses the same transaction for counter and online orders.
// A nonempty pickup slug is supplied only by trusted server-side checkout code.
// orderChannel labels an order by where it was placed.
func orderChannel(pickupSlug string) string {
	if pickupSlug != "" {
		return domain.OrderChannelOnlinePickup
	}
	return domain.OrderChannelCounter
}

func createOrderWithChannel(ctx context.Context, tx pgx.Tx, o domain.Order, pickupSlug string) (domain.Order, error) {
	// Serialise order numbering within the workspace, and read its tax rate.
	var tax domain.SaleTax
	var country, taxName string
	if err := tx.QueryRow(ctx,
		`SELECT sales_tax_rate::float8, prices_include_tax, currency, country, tax_name FROM workspaces WHERE id = $1 FOR UPDATE`, o.WorkspaceID).Scan(&tax.Rate, &tax.Inclusive, &o.Currency, &country, &taxName); err != nil {
		return domain.Order{}, fmt.Errorf("lock workspace: %w", err)
	}
	o.TaxName = currency.TaxFor(country, taxName, "").Label()

	if pickupSlug != "" {
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT enabled FROM storefronts WHERE workspace_id=$1 AND slug=$2 FOR SHARE`, o.WorkspaceID, pickupSlug).Scan(&enabled); errors.Is(err, pgx.ErrNoRows) || (err == nil && !enabled) {
			return domain.Order{}, ErrNotFound
		} else if err != nil {
			return domain.Order{}, err
		}
		if o.ClientToken == "" || o.TaxExempt || o.WalkIn {
			return domain.Order{}, errors.New("invalid pickup order")
		}
	}

	if o.ClientToken != "" {
		var id int
		err := tx.QueryRow(ctx,
			`SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, o.WorkspaceID, o.ClientToken).Scan(&id)
		if err == nil {
			return domain.Order{}, &ErrAlreadyPlaced{ID: id}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return domain.Order{}, fmt.Errorf("check token: %w", err)
		}
		if parked, err := parkedWithKey(ctx, tx, o.WorkspaceID, o.ClientToken); err != nil {
			return domain.Order{}, err
		} else if parked != 0 {
			return domain.Order{}, ErrKeyClosed
		}
	}

	if o.WalkIn {
		id, err := walkInCustomer(ctx, tx, o.WorkspaceID)
		if err != nil {
			return domain.Order{}, err
		}
		o.CustomerID = id
	}

	var level string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(NULLIF(TRIM(first_name || ' ' || last_name), ''), company), price_level
		 FROM customers WHERE id = $1 AND workspace_id = $2 AND status = 'active'
		 FOR SHARE`,
		o.CustomerID, o.WorkspaceID,
	).Scan(&o.CustomerName, &level); errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, ErrNotFound
	} else if err != nil {
		return domain.Order{}, fmt.Errorf("customer: %w", err)
	}

	// Lock the products in id order (avoids deadlocks between orders).
	ids := make([]int, len(o.Items))
	for i, it := range o.Items {
		ids[i] = it.ProductID
	}
	// Online orders never include age-restricted products (#1164), even
	// if one were published: the database constraint is the first guard,
	// this is the second.
	if pickupSlug != "" {
		if err := refuseAgeRestricted(ctx, tx, o.WorkspaceID, ids); err != nil {
			return domain.Order{}, err
		}
	}
	recipes, err := lockRecipes(ctx, tx, o.WorkspaceID, ids)
	if err != nil {
		return domain.Order{}, err
	}
	rows, err := tx.Query(ctx, `
		SELECT id, sku, name, price::float8, wholesale_price::float8, stock_quantity, NOT track_stock, sold_out
		FROM products
		WHERE workspace_id = $1 AND id = ANY($2) AND status = 'active'
		ORDER BY id
		FOR UPDATE`, o.WorkspaceID, ids)
	if err != nil {
		return domain.Order{}, fmt.Errorf("lock products: %w", err)
	}
	var locked []domain.Product
	for rows.Next() {
		var p domain.Product
		if err := rows.Scan(&p.ID, &p.SKU, &p.Name, &p.Price, &p.WholesalePrice, &p.StockQuantity, &p.MadeToOrder, &p.SoldOut); err != nil {
			rows.Close()
			return domain.Order{}, fmt.Errorf("scan product: %w", err)
		}
		locked = append(locked, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return domain.Order{}, fmt.Errorf("products: %w", err)
	}
	// Packs and quantity prices come from the catalog, never the form.
	if err := loadCatalogExtras(ctx, tx, o.WorkspaceID, locked); err != nil {
		return domain.Order{}, err
	}
	products := map[int]*domain.Product{}
	for i := range locked {
		products[locked[i].ID] = &locked[i]
	}
	if o.Fixed != nil && (pickupSlug != "" || o.TaxExempt || len(o.Fixed.Lines) != len(o.Items)) {
		return domain.Order{}, errors.New("invalid fixed-price order")
	}

	lines := make([]domain.PriceLine, len(o.Items))
	need := map[int]int{} // single units per product, across its lines
	for i, it := range o.Items {
		p, ok := products[it.ProductID]
		if !ok {
			return domain.Order{}, ErrNotFound
		}
		retail, wholesale, tiers := p.Price, p.WholesalePrice, p.Tiers
		o.Items[i].SKU, o.Items[i].Name, o.Items[i].PackUnits, o.Items[i].PackName = p.SKU, p.Name, 1, ""
		if it.PackID != 0 {
			var pk *domain.Pack
			for j := range p.Packs {
				if p.Packs[j].ID == it.PackID && p.Packs[j].Active {
					pk = &p.Packs[j]
				}
			}
			if pk == nil {
				return domain.Order{}, ErrNotFound
			}
			retail, wholesale, tiers = pk.Price, pk.WholesalePrice, pk.Tiers
			o.Items[i].PackUnits, o.Items[i].PackName = pk.Units, pk.Name
			o.Items[i].Name = p.Name + " — " + pk.Name
			if pk.SKU != "" {
				o.Items[i].SKU = pk.SKU
			}
		}
		unit, note := domain.SellPrice(retail, wholesale, tiers, level, it.Quantity)
		if pickupSlug != "" {
			if it.PackID != 0 {
				return domain.Order{}, ErrNotFound
			}
			// Product rows are already locked. Never accept a browser price.
			err := tx.QueryRow(ctx, `SELECT (online_price*100)::bigint FROM products WHERE workspace_id=$1 AND id=$2 AND status='active' AND online_published AND online_pickup AND online_price IS NOT NULL`, o.WorkspaceID, it.ProductID).Scan(&unit)
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.Order{}, ErrNotFound
			}
			if err != nil {
				return domain.Order{}, err
			}
			note = "Online pickup"
		}
		if o.Fixed != nil {
			unit, note = o.Fixed.Lines[i].Unit, o.Fixed.Source
		}
		o.Items[i].UnitPrice, o.Items[i].PriceNote = domain.Dollars(unit), note
		if p.MadeToOrder && p.SoldOut {
			return domain.Order{}, &ErrInsufficientStock{Product: p.Name, SoldOut: true}
		}
		if !p.MadeToOrder {
			need[it.ProductID] += o.Items[i].StockUnits()
		}
		lines[i] = domain.PriceLine{UnitCents: unit, Quantity: it.Quantity, Discount: it.LineDiscount, Tax: p.Tax}
	}
	for id, n := range need {
		if p := products[id]; p.StockQuantity < n {
			return domain.Order{}, &ErrInsufficientStock{Product: p.Name, Available: p.StockQuantity}
		}
	}
	if o.TaxExempt {
		// What that does to a price that includes the tax is the owner's
		// choice. Read after the workspace lock, which every change to it
		// takes, so it is the choice in force with the rate above.
		tax.Exempt = true
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM business_finance_settings WHERE workspace_id = $1 AND no_tax_price = 'reduce')`,
			o.WorkspaceID).Scan(&tax.NoTaxReduces); err != nil {
			return domain.Order{}, fmt.Errorf("no-tax price: %w", err)
		}
	}
	var priced []domain.PricedLine
	var totals domain.SaleTotals
	if o.Fixed != nil {
		quantities := make([]int, len(o.Items))
		for i, it := range o.Items {
			quantities[i] = it.Quantity
		}
		priced, totals, tax, err = o.Fixed.Price(quantities, tax.Rate)
	} else {
		priced, totals, err = domain.PriceSale(lines, o.OrderDiscount, tax)
	}
	if err != nil {
		return domain.Order{}, err
	}

	if err := tx.QueryRow(ctx, `
		INSERT INTO orders (workspace_id, number, customer_id, order_date, status, notes, client_token, channel, service)
		VALUES ($1, (SELECT COALESCE(MAX(number), 0) + 1 FROM orders WHERE workspace_id = $1), $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, number, created_at, updated_at`,
		o.WorkspaceID, o.CustomerID, o.OrderDate, o.Status, o.Notes, o.ClientToken, orderChannel(pickupSlug), o.Service,
	).Scan(&o.ID, &o.Number, &o.CreatedAt, &o.UpdatedAt); err != nil {
		return domain.Order{}, fmt.Errorf("insert order: %w", err)
	}

	for i, it := range o.Items {
		o.Items[i].Sold = priced[i].Sold
		// The unit price was worked out above from the locked catalog rows;
		// the line total must match what was priced.
		var itemID int
		if err := tx.QueryRow(ctx, `
			INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, discount, line_total,
			                         pack_id, pack_units, price_note, unit_cost_snapshot,
			                         tax_category, tax_kind, tax_rate, net_cents, tax_cents, stock_tracked)
			VALUES ($1, $2, $3, $4, $5::int, $6::numeric, $7::numeric, $6::numeric * $5::int - $7::numeric,
			        NULLIF($8, 0), $9, $10, (SELECT NULLIF(cost, 0) FROM products WHERE id = $2 AND workspace_id = $11),
			        NULLIF($12, ''), $13, $14, $15, $16, $17)
			RETURNING id, unit_price::float8, discount::float8, line_total::float8`,
			o.ID, it.ProductID, o.Items[i].SKU, o.Items[i].Name, it.Quantity,
			domain.DecimalString(lines[i].UnitCents), domain.DecimalString(priced[i].Discount),
			it.PackID, o.Items[i].PackUnits, o.Items[i].PriceNote, o.WorkspaceID,
			o.Items[i].Sold.Category, o.Items[i].Sold.Kind, o.Items[i].Sold.Rate, o.Items[i].Sold.Net, o.Items[i].Sold.TaxCents,
			!products[it.ProductID].MadeToOrder,
		).Scan(&itemID, &o.Items[i].UnitPrice, &o.Items[i].Discount, &o.Items[i].LineTotal); err != nil {
			return domain.Order{}, fmt.Errorf("insert item: %w", err)
		}
		if recipe := recipes[it.ProductID]; len(recipe) > 0 && products[it.ProductID].MadeToOrder {
			if err := useIngredients(ctx, tx, o.WorkspaceID, itemID, o.Items[i].StockUnits(), recipe, need); err != nil {
				return domain.Order{}, err
			}
		}
		if domain.Cents(o.Items[i].LineTotal) != priced[i].Net {
			return domain.Order{}, fmt.Errorf("line %d: stored total %.2f does not match priced %d cents", i, o.Items[i].LineTotal, priced[i].Net)
		}
	}
	// Take stock once per product, in id order, recording each movement.
	stockIDs := make([]int, 0, len(need))
	for id := range need {
		stockIDs = append(stockIDs, id)
	}
	sort.Ints(stockIDs)
	for _, id := range stockIDs {
		if _, err := moveStock(ctx, tx, o.WorkspaceID, id, -need[id], domain.StockSale, "", o.ID, o.CreatedBy); err != nil {
			return domain.Order{}, err
		}
	}

	o.TaxRate, o.TaxInclusive = tax.Rate, tax.Inclusive
	if tax.Exempt {
		o.TaxRate = 0
	} else if rates := o.TaxByRate(); len(rates) == 1 {
		o.TaxRate = rates[0].Rate
	}
	if err := tx.QueryRow(ctx, `
		UPDATE orders SET subtotal = $2::numeric, discount = $3::numeric, tax_rate = $4, tax = $5::numeric, total = $6::numeric,
		                  tax_inclusive = $7, tax_name = $8, tax_removed = $9::numeric
		WHERE id = $1
		RETURNING subtotal::float8, discount::float8, tax::float8, total::float8, tax_removed::float8`,
		o.ID, domain.DecimalString(totals.Subtotal), domain.DecimalString(totals.OrderDiscount+totals.TaxRemoved), o.TaxRate,
		domain.DecimalString(totals.Tax), domain.DecimalString(totals.Total), o.TaxInclusive, o.TaxName, domain.DecimalString(totals.TaxRemoved),
	).Scan(&o.Subtotal, &o.Discount, &o.Tax, &o.Total, &o.TaxRemoved); err != nil {
		return domain.Order{}, fmt.Errorf("total: %w", err)
	}
	return o, nil
}

// soldColumns and soldDest read how order item oi was taxed when it was sold.
const soldColumns = `COALESCE(oi.tax_category, ''), COALESCE(oi.tax_kind, ''), COALESCE(oi.tax_rate, 0)::float8,
	COALESCE(oi.net_cents, 0), COALESCE(oi.tax_cents, 0), oi.net_cents IS NOT NULL`

func soldDest(s *domain.TaxedLine) []any {
	return []any{&s.Category, &s.Kind, &s.Rate, &s.Net, &s.TaxCents, &s.Taxed}
}

func (r *orderRepository) Get(ctx context.Context, workspaceID, orderID int) (domain.Order, error) {
	var o domain.Order
	var country, taxName string
	err := r.repos.DB.QueryRow(ctx, `
		SELECT o.id, o.workspace_id, o.number, o.customer_id,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       o.order_date, o.status, o.notes, o.channel, o.service, o.subtotal::float8, o.discount::float8, o.tax_rate::float8,
		       o.tax::float8, o.total::float8, o.created_at, o.updated_at,
		       COALESCE(i.id, 0), COALESCE(i.number, 0), COALESCE(i.status = 'void', false),
		       EXISTS (SELECT 1 FROM accounting_journals j WHERE j.workspace_id = o.workspace_id AND j.source_key = 'pos-sale:' || o.id::text AND j.posted),
		       pw.pickup_details, w.country, w.tax_name, COALESCE(o.tax_name, ''), o.tax_inclusive,
		       COALESCE(i.seller_tax_number, w.tax_number), o.tax_removed::float8
		FROM orders o
		JOIN workspaces w ON w.id = o.workspace_id
		JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
		LEFT JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id
		LEFT JOIN pickup_workflows pw ON pw.order_id = o.id
		WHERE o.id = $1 AND o.workspace_id = $2`, orderID, workspaceID,
	).Scan(&o.ID, &o.WorkspaceID, &o.Number, &o.CustomerID, &o.CustomerName,
		&o.OrderDate, &o.Status, &o.Notes, &o.Channel, &o.Service, &o.Subtotal, &o.Discount, &o.TaxRate,
		&o.Tax, &o.Total, &o.CreatedAt, &o.UpdatedAt,
		&o.InvoiceID, &o.InvoiceNumber, &o.InvoiceVoid, &o.SalePosted, &o.PickupDetails,
		&country, &taxName, &o.TaxName, &o.TaxInclusive, &o.SellerTaxNumber, &o.TaxRemoved)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, ErrNotFound
	}
	if err != nil {
		return domain.Order{}, fmt.Errorf("get order: %w", err)
	}
	if o.TaxName == "" { // placed before orders kept it
		o.TaxName = currency.TaxFor(country, taxName, "").Label()
	}

	items, err := r.repos.DB.Query(ctx, `
		SELECT id, product_id, sku, name, quantity, unit_price::float8, discount::float8, line_total::float8,
		       COALESCE(pack_id, 0), pack_units, price_note,
		       COALESCE((SELECT SUM(ri.quantity) FROM sale_reversal_items ri WHERE ri.item_id = oi.id), 0)::int, NOT stock_tracked, `+soldColumns+`
		FROM order_items oi WHERE order_id = $1 ORDER BY id`, o.ID)
	if err != nil {
		return domain.Order{}, fmt.Errorf("get items: %w", err)
	}
	for items.Next() {
		var it domain.OrderItem
		if err := items.Scan(append([]any{&it.ID, &it.ProductID, &it.SKU, &it.Name, &it.Quantity, &it.UnitPrice, &it.Discount, &it.LineTotal,
			&it.PackID, &it.PackUnits, &it.PriceNote, &it.Reversed, &it.MadeToOrder}, soldDest(&it.Sold)...)...); err != nil {
			items.Close()
			return domain.Order{}, fmt.Errorf("scan item: %w", err)
		}
		o.Items = append(o.Items, it)
	}
	items.Close()
	if err := items.Err(); err != nil {
		return domain.Order{}, fmt.Errorf("get items: %w", err)
	}

	if o.InvoiceID == 0 {
		return o, nil
	}
	pays, err := r.repos.DB.Query(ctx, `
		SELECT id, paid_on, amount::float8, method, reference, note, recorded_by_email, created_at
		FROM invoice_payments WHERE invoice_id = $1 AND workspace_id = $2 ORDER BY id`, o.InvoiceID, workspaceID)
	if err != nil {
		return domain.Order{}, fmt.Errorf("get payments: %w", err)
	}
	defer pays.Close()
	for pays.Next() {
		p := domain.InvoicePayment{InvoiceID: o.InvoiceID}
		if err := pays.Scan(&p.ID, &p.PaidOn, &p.Amount, &p.Method, &p.Reference, &p.Note, &p.RecordedBy, &p.CreatedAt); err != nil {
			return domain.Order{}, fmt.Errorf("scan payment: %w", err)
		}
		o.Payments = append(o.Payments, p)
	}
	pays.Close()
	if err := pays.Err(); err != nil {
		return domain.Order{}, err
	}
	reversals, err := r.repos.DB.Query(ctx, `
		SELECT id, kind, reversal_date, reason, net_cents, tax_cents
		FROM sale_reversals WHERE order_id = $1 ORDER BY id`, o.ID)
	if err != nil {
		return domain.Order{}, err
	}
	o.Reversals, err = pgx.CollectRows(reversals, func(row pgx.CollectableRow) (domain.SaleReversal, error) {
		var reversal domain.SaleReversal
		err := row.Scan(&reversal.ID, &reversal.Kind, &reversal.Date, &reversal.Reason, &reversal.NetCents, &reversal.TaxCents)
		return reversal, err
	})
	if err != nil || len(o.Reversals) == 0 {
		return o, err
	}
	// What each reversal returned and whether it went back to stock (#447).
	lines, err := r.repos.DB.Query(ctx, `
		SELECT ri.reversal_id, COALESCE(oi.product_id, 0), oi.name, ri.quantity, ri.restocked
		FROM sale_reversal_items ri
		JOIN sale_reversals sr ON sr.id = ri.reversal_id
		JOIN order_items oi ON oi.id = ri.item_id
		WHERE sr.order_id = $1
		ORDER BY ri.reversal_id, oi.id`, o.ID)
	if err != nil {
		return domain.Order{}, fmt.Errorf("reversal lines: %w", err)
	}
	defer lines.Close()
	byID := make(map[int]int, len(o.Reversals))
	for i, reversal := range o.Reversals {
		byID[reversal.ID] = i
	}
	for lines.Next() {
		var id int
		var line domain.ReversalLine
		if err := lines.Scan(&id, &line.ProductID, &line.Name, &line.Quantity, &line.Restocked); err != nil {
			return domain.Order{}, fmt.Errorf("scan reversal line: %w", err)
		}
		if i, ok := byID[id]; ok {
			o.Reversals[i].Lines = append(o.Reversals[i].Lines, line)
		}
	}
	return o, lines.Err()
}

func (r *orderRepository) PlacedWith(ctx context.Context, workspaceID int, token string) (int, error) {
	if token == "" {
		return 0, nil
	}
	var id int
	err := r.repos.DB.QueryRow(ctx,
		`SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, workspaceID, token).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("order by token: %w", err)
	}
	return id, nil
}

func (r *orderRepository) KeyClosed(ctx context.Context, workspaceID int, token string) (bool, error) {
	id, err := parkedWithKey(ctx, r.repos.DB, workspaceID, token)
	return id != 0, err
}

func (r *orderRepository) CloseKey(ctx context.Context, workspaceID, by int, token string) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	orderID, parkedID, err := lockSaleKey(ctx, tx, workspaceID, token)
	if err != nil || orderID != 0 || parkedID != 0 || token == "" {
		return orderID, err
	}
	// Kept as a parked sale already thrown away: it is on no list, and
	// placing or parking an order looks here for its key. Once keys are no
	// longer looked for (parkedWithKey) the row has done its work, so nobody
	// can pile them up.
	const mine = ` FROM parked_sales WHERE workspace_id = $1 AND COALESCE(parked_by, 0) = $2 AND status = 'discarded' AND payload ? 'started_over'`
	if _, err := tx.Exec(ctx, `DELETE`+mine+` AND created_at BETWEEN NOW() - INTERVAL '90 days' AND NOW() - INTERVAL '8 days'`, workspaceID, by); err != nil {
		return 0, fmt.Errorf("drop old tokens: %w", err)
	}
	var recent int
	if err := tx.QueryRow(ctx, `SELECT count(*)`+mine+` AND created_at > NOW() - INTERVAL '1 hour'`, workspaceID, by).Scan(&recent); err != nil {
		return 0, fmt.Errorf("count closed tokens: %w", err)
	}
	if recent >= maxClosedKeys {
		return 0, ErrTooManyKeys
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO parked_sales (workspace_id, parked_by, items, payload, status, closed_by, closed_at, expires_at)
		VALUES ($1, NULLIF($2, 0), 1, jsonb_build_object('token', $3::text, 'lines', '[]'::jsonb, 'started_over', true), 'discarded', NULLIF($2, 0), NOW(), NOW())`,
		workspaceID, by, token); err != nil {
		return 0, fmt.Errorf("close token: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return 0, nil
}

func (r *orderRepository) Currency(ctx context.Context, workspaceID int) (string, error) {
	var code string
	err := r.repos.DB.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1`, workspaceID).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("currency: %w", err)
	}
	return code, nil
}

func (r *orderRepository) TaxRate(ctx context.Context, workspaceID int) (float64, error) {
	var rate float64
	err := r.repos.DB.QueryRow(ctx, `SELECT sales_tax_rate::float8 FROM workspaces WHERE id = $1`, workspaceID).Scan(&rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("tax rate: %w", err)
	}
	return rate, nil
}

func (r *orderRepository) SetTaxRate(ctx context.Context, workspaceID, userID int, rate float64) error {
	return setTaxRate(ctx, r.repos, workspaceID, userID, rate)
}

func (r *orderRepository) SaleTax(ctx context.Context, workspaceID int) (domain.SaleTax, error) {
	var t domain.SaleTax
	err := r.repos.DB.QueryRow(ctx, `
		SELECT w.sales_tax_rate::float8, w.prices_include_tax, COALESCE(f.no_tax_price = 'reduce', FALSE)
		FROM workspaces w LEFT JOIN business_finance_settings f ON f.workspace_id = w.id
		WHERE w.id = $1`, workspaceID).Scan(&t.Rate, &t.Inclusive, &t.NoTaxReduces)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, fmt.Errorf("sale tax: %w", err)
	}
	return t, nil
}

func (r *orderRepository) List(ctx context.Context, workspaceID, limit int) ([]domain.Order, error) {
	page, err := r.Page(ctx, workspaceID, OrderPage{Limit: limit})
	return page.Orders, err
}

func (r *orderRepository) Page(ctx context.Context, workspaceID int, q OrderPage) (OrderPageResult, error) {
	var page OrderPageResult
	// One more than the page holds tells whether there are older orders.
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, number FROM orders
		WHERE workspace_id = $1 AND ($2 = 0 OR number < $2)
		  AND (NOT $4 OR (channel = $5 AND status = $6))
		ORDER BY number DESC LIMIT $3 + 1`,
		workspaceID, q.Before, q.Limit, q.PickupOnly, domain.OrderChannelOnlinePickup, domain.OrderStatusOpen)
	if err != nil {
		return page, fmt.Errorf("page orders: %w", err)
	}
	ids := []int{}
	var id, number, last int
	_, err = pgx.ForEachRow(rows, []any{&id, &number}, func() error {
		if len(ids) == q.Limit {
			page.Older = last
			return nil
		}
		ids, last = append(ids, id), number
		return nil
	})
	if err != nil {
		return page, fmt.Errorf("page orders: %w", err)
	}
	if page.Older > 0 && q.Before == 0 && !q.PickupOnly && q.OpenLimit > 0 {
		rows, err := r.repos.DB.Query(ctx, `
			SELECT id FROM orders WHERE workspace_id = $1 AND status = $2 AND number < $3
			ORDER BY number DESC LIMIT $4`, workspaceID, domain.OrderStatusOpen, page.Older, q.OpenLimit)
		if err != nil {
			return page, fmt.Errorf("older open orders: %w", err)
		}
		open, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return page, fmt.Errorf("older open orders: %w", err)
		}
		ids = append(ids, open...)
	}
	if q.Include > 0 {
		ids = append(ids, q.Include) // the workspace is checked in listIDs
	}
	page.Orders, err = r.listIDs(ctx, workspaceID, ids)
	return page, err
}

// listIDs reads the workspace's orders among ids, newest first, with
// customer names, invoices and items.
func (r *orderRepository) listIDs(ctx context.Context, workspaceID int, want []int) ([]domain.Order, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.id, o.workspace_id, o.number, o.customer_id,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       o.order_date, o.status, o.notes, o.channel, o.service, o.subtotal::float8, o.discount::float8, o.tax_rate::float8,
		       o.tax::float8, o.total::float8, o.created_at, o.updated_at,
		       COALESCE(i.id, 0), COALESCE(i.number, 0), COALESCE(i.status = 'void', false),
		       w.country, w.tax_name, COALESCE(o.tax_name, ''), o.tax_inclusive, o.tax_removed::float8
		FROM orders o
		JOIN workspaces w ON w.id = o.workspace_id
		JOIN customers c ON c.id = o.customer_id
		LEFT JOIN invoices i ON i.order_id = o.id
		WHERE o.workspace_id = $1 AND o.id = ANY($2)
		ORDER BY o.number DESC`, workspaceID, want)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	var out []domain.Order
	index := map[int]int{}
	ids := []int{}
	for rows.Next() {
		var o domain.Order
		var country, taxName string
		if err := rows.Scan(&o.ID, &o.WorkspaceID, &o.Number, &o.CustomerID, &o.CustomerName,
			&o.OrderDate, &o.Status, &o.Notes, &o.Channel, &o.Service, &o.Subtotal, &o.Discount, &o.TaxRate,
			&o.Tax, &o.Total, &o.CreatedAt, &o.UpdatedAt,
			&o.InvoiceID, &o.InvoiceNumber, &o.InvoiceVoid, &country, &taxName, &o.TaxName, &o.TaxInclusive, &o.TaxRemoved); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan order: %w", err)
		}
		if o.TaxName == "" { // placed before orders kept it
			o.TaxName = currency.TaxFor(country, taxName, "").Label()
		}
		index[o.ID] = len(out)
		ids = append(ids, o.ID)
		out = append(out, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	if len(ids) == 0 {
		return out, nil
	}

	items, err := r.repos.DB.Query(ctx, `
		SELECT order_id, product_id, sku, name, quantity, unit_price::float8, discount::float8, line_total::float8,
		       COALESCE(pack_id, 0), pack_units, price_note, `+soldColumns+`
		FROM order_items oi WHERE order_id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	defer items.Close()
	for items.Next() {
		var orderID int
		var it domain.OrderItem
		if err := items.Scan(append([]any{&orderID, &it.ProductID, &it.SKU, &it.Name, &it.Quantity, &it.UnitPrice, &it.Discount, &it.LineTotal,
			&it.PackID, &it.PackUnits, &it.PriceNote}, soldDest(&it.Sold)...)...); err != nil {
			return nil, fmt.Errorf("scan item: %w", err)
		}
		o := &out[index[orderID]]
		o.Items = append(o.Items, it)
	}
	return out, items.Err()
}

func (r *orderRepository) SetStatus(ctx context.Context, workspaceID, orderID int, status string) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	// Before the order too: a refund locks the workspace, then the order.
	// Fulfilling may issue an invoice, whose numbering needs the workspace
	// itself, as creating one does.
	if status == domain.OrderStatusFulfilled {
		if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
			return err
		}
	} else if err := shareWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
	var current, channel string
	if err := tx.QueryRow(ctx,
		`SELECT status, channel FROM orders WHERE id = $1 AND workspace_id = $2 FOR UPDATE`,
		orderID, workspaceID).Scan(&current, &channel); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("lock order: %w", err)
	}
	// Checked before the open-status test so a repeated cancel of a
	// declined pickup also goes to the decline path, which replays it.
	if status == domain.OrderStatusCancelled && channel == domain.OrderChannelOnlinePickup {
		return ErrPickupDeclineRequired
	}
	if current != domain.OrderStatusOpen {
		return ErrStatusChange
	}
	if status == domain.OrderStatusFulfilled && channel == domain.OrderChannelOnlinePickup {
		return ErrPickupHandoffRequired
	}

	if status == domain.OrderStatusCancelled {
		if err := cancelOrderTx(ctx, tx, workspaceID, orderID); err != nil {
			return err
		}
	}
	if status == domain.OrderStatusFulfilled {
		// The goods are handed over: a pay-later order with no invoice is
		// invoiced now, so its sale, its cost and what the customer owes
		// reach the books with them (#1662), as an unpaid pickup's handover
		// does (#1108). An order that already has one keeps it. One whose
		// invoice was voided can't get a second, so it is not fulfilled:
		// its sale would be missing from the books while the page called
		// it done. Nothing changes; the owner cancels it and places a new
		// order. (A pickup handover goes ahead and the pickup check lists
		// it; the orders page has no such check.)
		var voided bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invoices WHERE order_id = $1 AND workspace_id = $2)
			AND NOT EXISTS (SELECT 1 FROM invoices WHERE order_id = $1 AND workspace_id = $2 AND status <> 'void')`,
			orderID, workspaceID).Scan(&voided); err != nil {
			return fmt.Errorf("check invoice: %w", err)
		}
		if voided {
			return ErrOrderInvoiceVoided
		}
		day, err := businessDay(ctx, tx, workspaceID, time.Now())
		if err != nil {
			return err
		}
		if _, err := issueHandoverInvoice(ctx, tx, workspaceID, orderID, day, InvoiceTermsDays, 0); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE orders SET status = $2, updated_at = NOW() WHERE id = $1`, orderID, status); err != nil {
		return fmt.Errorf("set status: %w", err)
	}
	return tx.Commit(ctx)
}

// cancelOrderTx does what cancelling an open order needs before its status
// changes: refuse an invoiced order, put its stock back once, cancel its
// pickup task, and tell an online pickup customer. The caller holds the
// order row lock and sets the status.
func cancelOrderTx(ctx context.Context, tx pgx.Tx, workspaceID, orderID int) error {
	return cancelOrderWith(ctx, tx, workspaceID, orderID, nil)
}

// cancelOrderWith is cancelOrderTx with an option: when reverse is set, an
// invoiced order is cancelled too, after its payments are reversed and its
// invoice voided in the same transaction (#530). The caller must already
// hold the workspace lock (lockDrawerWorkspace) before the order lock.
func cancelOrderWith(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, reverse *invoiceReversal) error {
	var invoiced bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM invoices WHERE order_id = $1 AND status <> 'void')`,
		orderID).Scan(&invoiced); err != nil {
		return fmt.Errorf("check invoice: %w", err)
	}
	if invoiced {
		if reverse == nil {
			return ErrOrderInvoiced
		}
		if err := reverseOrderInvoices(ctx, tx, workspaceID, orderID, *reverse); err != nil {
			return err
		}
	}
	// Only lines that took stock when they were sold give it back: the
	// product may have been switched to or from made to order since (#1158).
	// A dish gives back the ingredients it took (#1529).
	rows, err := tx.Query(ctx, `
		SELECT product_id, SUM(n)::int FROM (
			SELECT product_id, quantity * pack_units AS n FROM order_items WHERE order_id = $1 AND stock_tracked
			UNION ALL
			SELECT x.product_id, x.units_taken FROM order_item_ingredients x
			JOIN order_items i ON i.id = x.item_id WHERE i.order_id = $1 AND x.units_taken > 0
		) t GROUP BY product_id ORDER BY product_id`, orderID)
	if err != nil {
		return fmt.Errorf("restock: %w", err)
	}
	back := map[int]int{}
	var pids []int
	for rows.Next() {
		var pid, n int
		if err := rows.Scan(&pid, &n); err != nil {
			rows.Close()
			return fmt.Errorf("restock: %w", err)
		}
		back[pid] = n
		pids = append(pids, pid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("restock: %w", err)
	}
	for _, pid := range pids {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE`, pid); err != nil {
			return fmt.Errorf("lock product: %w", err)
		}
		if _, err := moveStock(ctx, tx, workspaceID, pid, back[pid], domain.StockCancelled, "", orderID, domain.User{}); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tasks SET status = $3, cancel_reason = 'Pickup order cancelled',
			cancelled_at = NOW(), updated_at = NOW()
		WHERE workspace_id = $1 AND pickup_order_id = $2 AND status IN ($4, $5, $6)
	`, workspaceID, orderID, domain.TaskCancelled, domain.TaskTodo, domain.TaskInProgress, domain.TaskSubmitted); err != nil {
		return fmt.Errorf("cancel pickup task: %w", err)
	}
	// Tell an online pickup customer, and drop emails that are now
	// wrong (#529). Counter orders have no pickup emails.
	if err := suppressStalePickupMail(ctx, tx, orderID); err != nil {
		return fmt.Errorf("suppress pickup email: %w", err)
	}
	if _, err := EnqueuePickupMail(ctx, tx, orderID, PickupEventCancelled); err != nil {
		return err
	}
	return nil
}
