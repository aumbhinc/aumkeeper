package services

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// ErrOrderLookupMissing is shown when an order is not in the workspace.
var ErrOrderLookupMissing = errors.New("that order was not found")

// OrderLookupLimit caps how many matches a search shows.
const OrderLookupLimit = 50

// OrderTimelineService finds orders and explains what happened to them.
type OrderTimelineService struct {
	orders   repository.OrderRepository
	timeline repository.OrderTimelineRepository
}

func NewOrderTimelineService(orders repository.OrderRepository, timeline repository.OrderTimelineRepository) *OrderTimelineService {
	return &OrderTimelineService{orders: orders, timeline: timeline}
}

var receiptNumber = regexp.MustCompile(`(?i)^(?:ord-?)?0*(\d{1,9})$`)

// ParseOrderQuery reads one search box: a receipt number ("ORD-0042" or
// "42"), an order date ("2026-12-01"), or else part of a customer's name.
func ParseOrderQuery(q string) domain.OrderSearch {
	q = strings.Join(strings.Fields(q), " ")
	var s domain.OrderSearch
	if m := receiptNumber.FindStringSubmatch(q); m != nil {
		s.Number, _ = strconv.Atoi(m[1])
		return s
	}
	if _, err := time.Parse(time.DateOnly, q); err == nil {
		s.Date = q
		return s
	}
	s.Text = q
	return s
}

// Find returns the orders matching the search box and the optional status
// channel and service filters. An empty search with no filter returns nothing: a
// lookup needs something to look for.
func (s *OrderTimelineService) Find(ctx context.Context, workspaceID int, query, status, channel, service string) ([]domain.Order, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	search := ParseOrderQuery(query)
	switch status {
	case domain.OrderStatusOpen, domain.OrderStatusFulfilled, domain.OrderStatusCancelled:
		search.Status = status
	}
	if channel == domain.OrderChannelCounter || channel == domain.OrderChannelOnlinePickup {
		search.Channel = channel
	}
	if service == domain.OrderServiceDineIn || service == domain.OrderServiceTakeaway {
		search.Service = service
	}
	if search.Number == 0 && search.Date == "" && search.Text == "" && search.Status == "" && search.Channel == "" && search.Service == "" {
		return nil, nil
	}
	return s.timeline.Search(ctx, workspaceID, search, OrderLookupLimit)
}

// Timeline returns an order and its history. Missing history is shown as
// untimed events rather than left out.
func (s *OrderTimelineService) Timeline(ctx context.Context, workspaceID, orderID int) (domain.Order, []domain.OrderEvent, error) {
	if workspaceID <= 0 {
		return domain.Order{}, nil, ErrNoWorkspace
	}
	o, err := s.orders.Get(ctx, workspaceID, orderID)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Order{}, nil, ErrOrderLookupMissing
	}
	if err != nil {
		return domain.Order{}, nil, err
	}
	events, err := s.timeline.Events(ctx, workspaceID, orderID)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Order{}, nil, ErrOrderLookupMissing
	}
	return o, events, err
}
