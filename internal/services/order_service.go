package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// MaxOrderQuantity caps a single line's quantity.
const MaxOrderQuantity = 100000

type OrderService struct {
	repo repository.OrderRepository
	loc  *time.Location // for "today" when no order date is given
}

func NewOrderService(repo repository.OrderRepository, loc *time.Location) *OrderService {
	if loc == nil {
		loc = time.UTC
	}
	return &OrderService{repo: repo, loc: loc}
}

// FieldError is a problem with one form field ("customer", "items",
// "orderDate", ...) or "form" for the whole form.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Msg }

// Unwrap makes every FieldError match errors.Is(err, ErrInvalidInput).
func (e *FieldError) Unwrap() error { return ErrInvalidInput }

// CreateOrder validates and places an order: lines for the same product
// are combined, prices come from the catalog, and stock is taken out.
// Validation problems are returned as *FieldError.
func (s *OrderService) CreateOrder(ctx context.Context, o domain.Order) (domain.Order, error) {
	if o.WorkspaceID <= 0 {
		return domain.Order{}, ErrNoWorkspace
	}
	if o.CustomerID <= 0 {
		return domain.Order{}, &FieldError{"customer", "Choose a customer."}
	}

	var items []domain.OrderItem
	seen := map[int]int{}
	for _, it := range o.Items {
		if it.ProductID <= 0 {
			continue // empty row in the form
		}
		if it.Quantity <= 0 || it.Quantity > MaxOrderQuantity {
			return domain.Order{}, &FieldError{"items", fmt.Sprintf("Quantities must be between 1 and %d.", MaxOrderQuantity)}
		}
		if i, ok := seen[it.ProductID]; ok {
			items[i].Quantity += it.Quantity
			if items[i].Quantity > MaxOrderQuantity {
				return domain.Order{}, &FieldError{"items", fmt.Sprintf("Quantities must be between 1 and %d.", MaxOrderQuantity)}
			}
			continue
		}
		seen[it.ProductID] = len(items)
		items = append(items, domain.OrderItem{ProductID: it.ProductID, Quantity: it.Quantity})
	}
	if len(items) == 0 {
		return domain.Order{}, &FieldError{"items", "Add at least one product."}
	}
	o.Items = items

	if o.OrderDate.IsZero() {
		y, m, d := time.Now().In(s.loc).Date()
		o.OrderDate = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	o.Notes = strings.TrimSpace(o.Notes)
	o.Status = domain.OrderStatusOpen

	created, err := s.repo.Create(ctx, o)
	var short *repository.ErrInsufficientStock
	switch {
	case errors.As(err, &short):
		return domain.Order{}, &FieldError{"items", fmt.Sprintf("Not enough stock: only %d of %s left.", short.Available, short.Product)}
	case errors.Is(err, repository.ErrNotFound):
		return domain.Order{}, &FieldError{"form", "That customer or product is no longer available. Please check the order and try again."}
	}
	return created, err
}

// ListOrders returns a workspace's most recent orders, newest first.
func (s *OrderService) ListOrders(ctx context.Context, workspaceID int) ([]domain.Order, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID, 200)
}

// ErrOrderStatus is returned by SetOrderStatus for a status change that is
// not allowed.
var ErrOrderStatus = errors.New("only open orders can be fulfilled or cancelled")

// ErrOrderInvoiced is returned by SetOrderStatus when cancelling an order
// that has an invoice that is not void.
var ErrOrderInvoiced = errors.New("void the order's invoice before cancelling it")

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
	}
	return err
}
