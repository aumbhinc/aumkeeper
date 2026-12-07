package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeOrderRepo struct {
	created []domain.Order
	err     error
	status  map[int]string
}

func (f *fakeOrderRepo) Create(_ context.Context, o domain.Order) (domain.Order, error) {
	if f.err != nil {
		return domain.Order{}, f.err
	}
	o.ID, o.Number = len(f.created)+1, len(f.created)+1
	f.created = append(f.created, o)
	return o, nil
}

func (f *fakeOrderRepo) List(context.Context, int, int) ([]domain.Order, error) {
	return f.created, nil
}

func (f *fakeOrderRepo) SetStatus(_ context.Context, _, id int, status string) error {
	if f.err != nil {
		return f.err
	}
	if f.status == nil {
		f.status = map[int]string{}
	}
	f.status[id] = status
	return nil
}

func validOrder() domain.Order {
	return domain.Order{WorkspaceID: 1, CustomerID: 7, Items: []domain.OrderItem{{ProductID: 3, Quantity: 2}}}
}

func TestCreateOrderValidation(t *testing.T) {
	cases := map[string]struct {
		mutate func(*domain.Order)
		field  string
	}{
		"no customer":    {func(o *domain.Order) { o.CustomerID = 0 }, "customer"},
		"no items":       {func(o *domain.Order) { o.Items = nil }, "items"},
		"only blank row": {func(o *domain.Order) { o.Items = []domain.OrderItem{{ProductID: 0, Quantity: 0}} }, "items"},
		"zero quantity":  {func(o *domain.Order) { o.Items[0].Quantity = 0 }, "items"},
		"negative qty":   {func(o *domain.Order) { o.Items[0].Quantity = -1 }, "items"},
		"huge qty":       {func(o *domain.Order) { o.Items[0].Quantity = MaxOrderQuantity + 1 }, "items"},
		"combined too big": {func(o *domain.Order) {
			o.Items = []domain.OrderItem{{ProductID: 3, Quantity: MaxOrderQuantity}, {ProductID: 3, Quantity: 1}}
		}, "items"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			o := validOrder()
			tc.mutate(&o)
			repo := &fakeOrderRepo{}
			_, err := NewOrderService(repo, nil).CreateOrder(context.Background(), o)
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != tc.field {
				t.Fatalf("want error on %q, got %v", tc.field, err)
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid order must not be saved")
			}
		})
	}

	o := validOrder()
	o.WorkspaceID = 0
	if _, err := NewOrderService(&fakeOrderRepo{}, nil).CreateOrder(context.Background(), o); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("want ErrNoWorkspace, got %v", err)
	}
}

func TestCreateOrderCombinesLinesAndDefaults(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	repo := &fakeOrderRepo{}
	o := validOrder()
	o.Notes = "  leave at door "
	o.Status = domain.OrderStatusFulfilled // ignored: new orders are open
	o.Items = []domain.OrderItem{{ProductID: 3, Quantity: 2}, {}, {ProductID: 4, Quantity: 1}, {ProductID: 3, Quantity: 5}}

	got, err := NewOrderService(repo, loc).CreateOrder(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0] != (domain.OrderItem{ProductID: 3, Quantity: 7}) || got.Items[1] != (domain.OrderItem{ProductID: 4, Quantity: 1}) {
		t.Fatalf("items not combined: %+v", got.Items)
	}
	if got.Status != domain.OrderStatusOpen || got.Notes != "leave at door" {
		t.Fatalf("status/notes: %q %q", got.Status, got.Notes)
	}
	y, m, d := time.Now().In(loc).Date()
	if got.OrderDate != time.Date(y, m, d, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("order date defaults to today in loc, got %v", got.OrderDate)
	}
}

func TestCreateOrderRepositoryErrors(t *testing.T) {
	_, err := NewOrderService(&fakeOrderRepo{err: &repository.ErrInsufficientStock{Product: "Rice", Available: 1}}, nil).
		CreateOrder(context.Background(), validOrder())
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Field != "items" || fe.Msg != "Not enough stock: only 1 of Rice left." {
		t.Fatalf("short stock: got %v", err)
	}

	_, err = NewOrderService(&fakeOrderRepo{err: repository.ErrNotFound}, nil).CreateOrder(context.Background(), validOrder())
	if !errors.As(err, &fe) || fe.Field != "form" {
		t.Fatalf("not found: got %v", err)
	}
}

func TestSetOrderStatus(t *testing.T) {
	repo := &fakeOrderRepo{}
	svc := NewOrderService(repo, nil)
	for _, bad := range []string{"", "open", "shipped"} {
		if err := svc.SetOrderStatus(context.Background(), 1, 5, bad); !errors.Is(err, ErrOrderStatus) {
			t.Errorf("%q: want ErrOrderStatus, got %v", bad, err)
		}
	}
	if err := svc.SetOrderStatus(context.Background(), 1, 5, domain.OrderStatusCancelled); err != nil || repo.status[5] != "cancelled" {
		t.Fatalf("cancel: %v %v", err, repo.status)
	}
	if err := NewOrderService(&fakeOrderRepo{err: repository.ErrStatusChange}, nil).
		SetOrderStatus(context.Background(), 1, 5, domain.OrderStatusFulfilled); !errors.Is(err, ErrOrderStatus) {
		t.Fatalf("already closed: want ErrOrderStatus, got %v", err)
	}
}

func TestOrderCode(t *testing.T) {
	if got := (domain.Order{Number: 42}).Code(); got != "ORD-0042" {
		t.Fatalf("got %q", got)
	}
}
