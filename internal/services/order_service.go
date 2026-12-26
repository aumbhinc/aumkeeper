package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// MaxOrderQuantity caps a single line's quantity.
const MaxOrderQuantity = 100000

type OrderService struct {
	repo repository.OrderRepository
	loc  *time.Location // for "today" when no order date is given
	now  func() time.Time
}

func NewOrderService(repo repository.OrderRepository, loc *time.Location) *OrderService {
	if loc == nil {
		loc = time.UTC
	}
	return &OrderService{repo: repo, loc: loc, now: time.Now}
}

// FieldError is a problem with one form field ("customer", "items",
// "orderDate", ...) or "form" for the whole form.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Msg }

// SaleDateError is returned by CreateSale when a charged sale is dated other
// than today's business date. Today is that date (midnight UTC carrier), for
// the form to offer instead.
type SaleDateError struct{ Today time.Time }

func (e *SaleDateError) Error() string {
	return fmt.Sprintf("The date was reset to today (%s) because a sale charged now must be dated today. Check it and charge again.", e.Today.Format("Jan 2, 2006"))
}

// MaxClientToken caps the length of an order page's one-time key.
const MaxClientToken = 64

// AlreadyPlacedError is returned by CreateOrder and CreateSale when the
// same order form was submitted twice; OrderID is the order the first
// submit placed.
type AlreadyPlacedError struct{ OrderID int }

func (e *AlreadyPlacedError) Error() string { return "this order was already placed" }

// prepareOrder validates o and fills in its defaults: lines for the same
// product are combined, and the date defaults to today.
func (s *OrderService) prepareOrder(o domain.Order, today time.Time) (domain.Order, error) {
	if o.WorkspaceID <= 0 {
		return domain.Order{}, ErrNoWorkspace
	}
	if o.CustomerID <= 0 && !o.WalkIn {
		return domain.Order{}, &FieldError{"customer", "Choose a customer."}
	}
	if o.WalkIn {
		o.CustomerID = 0
	}

	// Lines for the same product sold the same way (single units, or the
	// same pack, with the same choices) are combined.
	type key struct {
		product, pack int
		choices       string
	}
	var items []domain.OrderItem
	seen := map[key]int{}
	for _, it := range o.Items {
		if it.ProductID <= 0 {
			continue // empty row in the form
		}
		if it.PackID < 0 {
			it.PackID = 0
		}
		k := key{it.ProductID, it.PackID, choiceKey(it.Choices)}
		if it.Quantity <= 0 || it.Quantity > MaxOrderQuantity {
			return domain.Order{}, &FieldError{"items", fmt.Sprintf("Quantities must be between 1 and %d.", MaxOrderQuantity)}
		}
		if i, ok := seen[k]; ok {
			items[i].Quantity += it.Quantity
			if items[i].Quantity > MaxOrderQuantity {
				return domain.Order{}, &FieldError{"items", fmt.Sprintf("Quantities must be between 1 and %d.", MaxOrderQuantity)}
			}
			if !it.LineDiscount.IsZero() {
				if !items[i].LineDiscount.IsZero() {
					return domain.Order{}, &FieldError{"discount", "A product is in the order twice with a discount on each. Combine them into one line."}
				}
				items[i].LineDiscount = it.LineDiscount
			}
			continue
		}
		seen[k] = len(items)
		items = append(items, domain.OrderItem{ProductID: it.ProductID, PackID: it.PackID, Quantity: it.Quantity, LineDiscount: it.LineDiscount, Choices: it.Choices})
	}
	if len(items) == 0 {
		return domain.Order{}, &FieldError{"items", "Add at least one product."}
	}
	o.Items = items

	if !domain.ValidOrderService(o.Service) {
		return domain.Order{}, &FieldError{"service", "Choose Dine-in or Takeaway, or leave it blank."}
	}
	if len(o.ClientToken) > MaxClientToken {
		o.ClientToken = o.ClientToken[:MaxClientToken]
	}
	if o.OrderDate.IsZero() {
		o.OrderDate = today
	}
	o.Notes = strings.TrimSpace(o.Notes)
	o.Status = domain.OrderStatusOpen
	return o, nil
}

// today is the current date in the service's time zone (midnight UTC).
func (s *OrderService) today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// orderError turns repository errors from placing an order into form
// errors.
func orderError(err error) error {
	var short *repository.ErrInsufficientStock
	var placed *repository.ErrAlreadyPlaced
	var price *domain.PriceError
	var total *repository.ErrPaymentTotal
	var dated *repository.ErrSaleDateNotToday
	switch {
	case errors.As(err, &dated):
		return &SaleDateError{Today: dated.Today}
	case errors.As(err, &short):
		return &FieldError{"items", fmt.Sprintf("Not enough stock: only %d of %s left.", short.Available, short.Product)}
	case errors.Is(err, repository.ErrNotFound):
		return &FieldError{"form", "That customer or product is no longer available. Please check the order and try again."}
	case errors.As(err, &placed):
		return &AlreadyPlacedError{OrderID: placed.ID}
	case errors.As(err, &price):
		return &FieldError{"discount", price.Msg}
	case errors.As(err, &total):
		return &FieldError{"payment", fmt.Sprintf("The total is now %s, so the payment no longer matches. Nothing was charged. Check the sale and take the payment again.", currency.For(total.Currency).PlainAmount(total.Total))}
	}
	return err
}

// CreateOrder validates and places an order to be paid later: lines for
// the same product are combined, prices come from the catalog, discounts
// and sales tax are applied, and stock is taken out. Validation problems
// are returned as *FieldError; a repeated submit as *AlreadyPlacedError.
func (s *OrderService) CreateOrder(ctx context.Context, o domain.Order) (domain.Order, error) {
	o, err := s.prepareOrder(o, s.today(ctx))
	if err != nil {
		return domain.Order{}, err
	}
	created, err := s.repo.Create(ctx, o)
	if err != nil {
		return domain.Order{}, orderError(err)
	}
	return created, nil
}

// SaleInput is how a sale at the counter is paid: one payment, or several
// (a split payment). Tendered is the cash the customer handed over, when
// more than the cash payment; the difference is their change.
type SaleInput struct {
	Payments []PaymentInput
	Tendered float64
}

// CreateSale places an order and takes its payment in one go: the order
// is invoiced, the payments are recorded and it is marked fulfilled. The
// payments must add up to the order's total as the server prices it;
// otherwise nothing is saved and a *FieldError for "payment" says the new
// total. Change given for cash is noted on the cash payment.
func (s *OrderService) CreateSale(ctx context.Context, o domain.Order, in SaleInput, by domain.User) (domain.Order, error) {
	today := s.today(ctx)
	o, err := s.prepareOrder(o, today)
	if err != nil {
		return domain.Order{}, err
	}
	var pays []domain.InvoicePayment
	var cash int64
	cashAt := -1
	for _, p := range in.Payments {
		amount := domain.Cents(p.Amount)
		if amount == 0 && p.Method == "" {
			continue
		}
		if amount <= 0 || math.IsNaN(p.Amount) || p.Amount > 1e9 {
			return domain.Order{}, &FieldError{"payment", "Enter each payment's amount."}
		}
		if !slices.Contains(paymentMethodKeys(), p.Method) {
			return domain.Order{}, &FieldError{"payment", "Choose how they paid."}
		}
		ref := strings.Join(strings.Fields(p.Reference), " ")
		if utf8.RuneCountInString(ref) > 100 {
			return domain.Order{}, &FieldError{"payment", "Keep payment references under 100 characters."}
		}
		if p.Method == domain.PayCash {
			cash += amount
			cashAt = len(pays)
		}
		pays = append(pays, domain.InvoicePayment{
			Amount: domain.Dollars(amount), Method: p.Method, Reference: ref, RecordedBy: by.Email,
		})
	}
	if tendered := domain.Cents(in.Tendered); tendered > 0 && cashAt >= 0 {
		if tendered < cash {
			return domain.Order{}, &FieldError{"payment", "The cash handed over is less than the cash payment."}
		}
		if tendered > cash {
			code, err := s.repo.Currency(ctx, o.WorkspaceID)
			if err != nil {
				return domain.Order{}, orderError(err)
			}
			money := currency.For(code).Plain
			pays[cashAt].Note = fmt.Sprintf("Cash handed over %s, change %s", money(tendered), money(tendered-cash))
		}
	}

	created, err := s.repo.CreateSale(ctx, o, pays, by.ID, today)
	if err != nil {
		return domain.Order{}, orderError(err)
	}
	return created, nil
}

// GetOrder returns one of the workspace's orders with its payments.
// repository.ErrNotFound for an unknown order.
func (s *OrderService) GetOrder(ctx context.Context, workspaceID, orderID int) (domain.Order, error) {
	if workspaceID <= 0 {
		return domain.Order{}, ErrNoWorkspace
	}
	if orderID <= 0 {
		return domain.Order{}, repository.ErrNotFound
	}
	return s.repo.Get(ctx, workspaceID, orderID)
}

// PlacedWith returns the order an order form's one-time key placed, or 0
// if it placed none.
func (s *OrderService) PlacedWith(ctx context.Context, workspaceID int, token string) (int, error) {
	if workspaceID <= 0 {
		return 0, ErrNoWorkspace
	}
	if len(token) > MaxClientToken {
		token = token[:MaxClientToken]
	}
	return s.repo.PlacedWith(ctx, workspaceID, token)
}

// KeyClosed reports whether an order form's one-time key was used up
// without placing an order: its sale was parked or started over.
func (s *OrderService) KeyClosed(ctx context.Context, workspaceID int, token string) (bool, error) {
	if workspaceID <= 0 {
		return false, ErrNoWorkspace
	}
	return s.repo.KeyClosed(ctx, workspaceID, clientKey(token))
}

// StartOver uses up an order form's one-time key, so a charge still on its
// way with it can't be recorded after the sale is rung up again. It returns
// the order the key placed, or 0 when it placed none and now never will.
func (s *OrderService) StartOver(ctx context.Context, workspaceID int, token string, by domain.User) (int, error) {
	if workspaceID <= 0 {
		return 0, ErrNoWorkspace
	}
	if !saleKey.MatchString(token) {
		return 0, ErrSaleKey
	}
	return s.repo.CloseKey(ctx, workspaceID, by.ID, clientKey(token))
}

// ErrSaleKey is returned by StartOver for a key no order form was given.
var ErrSaleKey = errors.New("not an order form's one-time key")

var saleKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// clientKey is a one-time key as it is stored with an order.
func clientKey(token string) string {
	return token[:min(len(token), MaxClientToken)]
}

// TaxRate is the workspace's sales tax rate in percent.
func (s *OrderService) TaxRate(ctx context.Context, workspaceID int) (float64, error) {
	if workspaceID <= 0 {
		return 0, ErrNoWorkspace
	}
	return s.repo.TaxRate(ctx, workspaceID)
}

// SaleTax is how the workspace's next sale is taxed: the rate, and whether
// its prices already include the tax.
func (s *OrderService) SaleTax(ctx context.Context, workspaceID int) (domain.SaleTax, error) {
	if workspaceID <= 0 {
		return domain.SaleTax{}, ErrNoWorkspace
	}
	return s.repo.SaleTax(ctx, workspaceID)
}

// TaxAsked reports whether the business still has to say what tax it charges.
func (s *OrderService) TaxAsked(ctx context.Context, workspaceID int) (bool, error) {
	if workspaceID == 0 {
		return false, ErrNoWorkspace
	}
	return s.repo.TaxAsked(ctx, workspaceID)
}

// ErrTaxRate is returned by SetTaxRate for a rate out of range.
var ErrTaxRate = fmt.Errorf("enter a sales tax rate from 0 to %d%%, such as 8.25", domain.MaxSalesTaxRate)

// SetTaxRate sets the workspace's sales tax rate in percent (up to three
// decimals). It applies to orders placed from now on. Only someone who may
// change the financial settings can: anyone else gets repository.ErrNotFound.
func (s *OrderService) SetTaxRate(ctx context.Context, workspaceID, userID int, rate float64) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	if math.IsNaN(rate) || rate < 0 || rate > domain.MaxSalesTaxRate {
		return ErrTaxRate
	}
	return s.repo.SetTaxRate(ctx, workspaceID, userID, math.Round(rate*1000)/1000)
}

// ListOrders returns a workspace's most recent orders, newest first.
func (s *OrderService) ListOrders(ctx context.Context, workspaceID int) ([]domain.Order, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID, 200)
}

// Sizes of the Orders page: a page of orders, and the most older open orders
// shown with the first one.
const (
	orderPageSize      = 200
	olderOpenPageLimit = 500
)

// OrdersPage returns one page of orders, newest first: the newest ones, or
// those numbered below before. The first page also has older orders that are
// still open, and any page has order include, so an open order never drops
// out of reach (#1488).
func (s *OrderService) OrdersPage(ctx context.Context, workspaceID, before, include int, pickupOnly bool) (repository.OrderPageResult, error) {
	if workspaceID <= 0 {
		return repository.OrderPageResult{}, ErrNoWorkspace
	}
	return s.repo.Page(ctx, workspaceID, repository.OrderPage{
		Before: max(before, 0), Limit: orderPageSize, PickupOnly: pickupOnly, OpenLimit: olderOpenPageLimit, Include: max(include, 0),
	})
}

// ErrOrderStatus is returned by SetOrderStatus for a status change that is
// not allowed.
var ErrOrderStatus = errors.New("only open orders can be fulfilled or cancelled")

// ErrOrderInvoiced is returned by SetOrderStatus when cancelling an order
// that has an invoice that is not void.
var ErrOrderInvoiced = errors.New("void the order's invoice before cancelling it")

// ErrOrderInvoiceVoided is returned by SetOrderStatus when fulfilling an
// order whose invoice was voided: it can't have a second one, so nothing
// changes (#1662).
var ErrOrderInvoiceVoided = errors.New("the order's invoice was voided; cancel it and place a new order")

// SetOrderStatus marks an open order fulfilled or cancelled (cancelling
// restocks it). repository.ErrNotFound for an unknown order.
func (s *OrderService) SetOrderStatus(ctx context.Context, workspaceID, orderID int, status string) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	if status != domain.OrderStatusFulfilled && status != domain.OrderStatusCancelled {
		return ErrOrderStatus
	}
	err := s.repo.SetStatus(ctx, workspaceID, orderID, status)
	switch {
	case errors.Is(err, repository.ErrStatusChange):
		return ErrOrderStatus
	case errors.Is(err, repository.ErrOrderInvoiced):
		return ErrOrderInvoiced
	case errors.Is(err, repository.ErrOrderInvoiceVoided):
		return ErrOrderInvoiceVoided
	}
	return err
}

// ReverseSale previews or records a reversal using the current business date.
func (s *OrderService) ReverseSale(ctx context.Context, workspaceID, orderID int, actor domain.User, request domain.SaleReversal) (domain.SaleReversal, error) {
	request.Date = s.today(ctx)
	return s.repo.ReverseSale(ctx, workspaceID, orderID, actor, request)
}

// choiceKey tells lines apart by the choices picked on them, in any order
// (#1555): a burger with fries is not combined with one with salad.
func choiceKey(ids []int) string {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	return fmt.Sprint(sorted)
}
