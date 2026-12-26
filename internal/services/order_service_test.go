package services

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeOrderRepo struct {
	currency string
	sameDay  bool // refuse a charged sale whose order date is not the issue date, as the real repository does
	created  []domain.Order
	err      error
	status   map[int]string

	sales    [][]domain.InvoicePayment
	saleDay  time.Time
	taxRate  float64
	setRates []float64
}

func (f *fakeOrderRepo) CreateSale(_ context.Context, o domain.Order, p []domain.InvoicePayment, _ int, issue time.Time) (domain.Order, error) {
	if f.err != nil {
		return domain.Order{}, f.err
	}
	if f.sameDay && o.OrderDate.Format(time.DateOnly) != issue.Format(time.DateOnly) {
		return domain.Order{}, &repository.ErrSaleDateNotToday{Today: issue, Got: o.OrderDate}
	}
	o.ID, o.Number = len(f.created)+1, len(f.created)+1
	o.Payments, o.Status = p, domain.OrderStatusFulfilled
	f.created = append(f.created, o)
	f.sales = append(f.sales, p)
	f.saleDay = issue
	return o, nil
}

func (f *fakeOrderRepo) Get(_ context.Context, _, id int) (domain.Order, error) {
	for _, o := range f.created {
		if o.ID == id {
			return o, nil
		}
	}
	return domain.Order{}, repository.ErrNotFound
}

func (f *fakeOrderRepo) KeyClosed(context.Context, int, string) (bool, error) { return false, f.err }
func (f *fakeOrderRepo) CloseKey(ctx context.Context, ws, _ int, token string) (int, error) {
	return f.PlacedWith(ctx, ws, token)
}

func (f *fakeOrderRepo) PlacedWith(_ context.Context, _ int, token string) (int, error) {
	for _, o := range f.created {
		if token != "" && o.ClientToken == token {
			return o.ID, nil
		}
	}
	return 0, f.err
}

// currency defaults to "", which prints as US dollars.
func (f *fakeOrderRepo) Currency(context.Context, int) (string, error) { return f.currency, nil }

func (f *fakeOrderRepo) TaxRate(context.Context, int) (float64, error) { return f.taxRate, f.err }

func (f *fakeOrderRepo) TaxAsked(context.Context, int) (bool, error) { return false, f.err }

func (f *fakeOrderRepo) SaleTax(context.Context, int) (domain.SaleTax, error) {
	return domain.SaleTax{Rate: f.taxRate}, f.err
}

func (f *fakeOrderRepo) SetTaxRate(_ context.Context, _, _ int, rate float64) error {
	f.setRates = append(f.setRates, rate)
	return f.err
}

func (f *fakeOrderRepo) Create(_ context.Context, o domain.Order) (domain.Order, error) {
	if f.err != nil {
		return domain.Order{}, f.err
	}
	o.ID, o.Number = len(f.created)+1, len(f.created)+1
	f.created = append(f.created, o)
	return o, nil
}

func (f *fakeOrderRepo) Page(context.Context, int, repository.OrderPage) (repository.OrderPageResult, error) {
	panic("unexpected Page call")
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
	if len(got.Items) != 2 || !reflect.DeepEqual(got.Items[0], domain.OrderItem{ProductID: 3, Quantity: 7}) || !reflect.DeepEqual(got.Items[1], domain.OrderItem{ProductID: 4, Quantity: 1}) {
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

func TestCreateOrderWalkInAndDiscounts(t *testing.T) {
	repo := &fakeOrderRepo{}
	o := validOrder()
	o.CustomerID, o.WalkIn = 0, true
	o.Items = []domain.OrderItem{{ProductID: 3, Quantity: 1, LineDiscount: domain.Discount{Percent: 10}}, {ProductID: 3, Quantity: 2}}
	o.ClientToken = strings.Repeat("x", 100)
	got, err := NewOrderService(repo, nil).CreateOrder(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.WalkIn || got.CustomerID != 0 || len(got.Items) != 1 || got.Items[0].Quantity != 3 || got.Items[0].LineDiscount.Percent != 10 {
		t.Fatalf("walk-in order: %+v", got)
	}
	if len(got.ClientToken) != MaxClientToken {
		t.Fatalf("token not capped: %d", len(got.ClientToken))
	}

	o.Items = []domain.OrderItem{{ProductID: 3, Quantity: 1, LineDiscount: domain.Discount{Amount: 1}}, {ProductID: 3, Quantity: 1, LineDiscount: domain.Discount{Amount: 2}}}
	var fe *FieldError
	if _, err := NewOrderService(repo, nil).CreateOrder(context.Background(), o); !errors.As(err, &fe) || fe.Field != "discount" {
		t.Fatalf("two discounts on one product: %v", err)
	}
}

func TestCreateOrderPlacementErrors(t *testing.T) {
	var placed *AlreadyPlacedError
	if _, err := NewOrderService(&fakeOrderRepo{err: &repository.ErrAlreadyPlaced{ID: 9}}, nil).
		CreateOrder(context.Background(), validOrder()); !errors.As(err, &placed) || placed.OrderID != 9 {
		t.Fatalf("repeated submit: %v", err)
	}
	var fe *FieldError
	if _, err := NewOrderService(&fakeOrderRepo{err: &domain.PriceError{Line: -1, Msg: "too much"}}, nil).
		CreateOrder(context.Background(), validOrder()); !errors.As(err, &fe) || fe.Field != "discount" || fe.Msg != "too much" {
		t.Fatalf("discount too big: %v", err)
	}
	if _, err := NewOrderService(&fakeOrderRepo{err: &repository.ErrPaymentTotal{Total: 12.5}}, nil).
		CreateSale(context.Background(), validOrder(), SaleInput{Payments: []PaymentInput{{Amount: 10, Method: "card"}}}, domain.User{}); !errors.As(err, &fe) || fe.Field != "payment" || !strings.Contains(fe.Msg, "$12.50") {
		t.Fatalf("payment mismatch: %v", err)
	}
}

func TestCreateSalePayments(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	repo := &fakeOrderRepo{}
	svc := NewOrderService(repo, loc)
	by := domain.User{ID: 4, Email: "cashier@example.com"}

	got, err := svc.CreateSale(context.Background(), validOrder(), SaleInput{
		Payments: []PaymentInput{{Amount: 20, Method: "card", Reference: " 4242 "}, {Amount: 12.996, Method: "cash"}, {}},
		Tendered: 40,
	}, by)
	if err != nil {
		t.Fatal(err)
	}
	pays := repo.sales[0]
	if len(pays) != 2 || pays[0].Reference != "4242" || pays[0].RecordedBy != by.Email || pays[1].Amount != 13 {
		t.Fatalf("payments: %+v", pays)
	}
	if pays[1].Note != "Cash handed over $40.00, change $27.00" {
		t.Fatalf("change note: %q", pays[1].Note)
	}
	if got.Status != domain.OrderStatusFulfilled || repo.saleDay != svc.today(context.Background()) {
		t.Fatalf("sale: %+v on %v", got, repo.saleDay)
	}

	for name, in := range map[string]SaleInput{
		"bad method": {Payments: []PaymentInput{{Amount: 5, Method: "gold"}}},
		"no method":  {Payments: []PaymentInput{{Amount: 5}}},
		"negative":   {Payments: []PaymentInput{{Amount: -5, Method: "cash"}}},
		"short cash": {Payments: []PaymentInput{{Amount: 5, Method: "cash"}}, Tendered: 4},
		"long ref":   {Payments: []PaymentInput{{Amount: 5, Method: "card", Reference: strings.Repeat("9", 101)}}},
	} {
		var fe *FieldError
		if _, err := svc.CreateSale(context.Background(), validOrder(), in, by); !errors.As(err, &fe) || fe.Field != "payment" {
			t.Errorf("%s: want payment error, got %v", name, err)
		}
	}
	if len(repo.sales) != 1 {
		t.Fatal("invalid payments must not be saved")
	}
}

func TestSetTaxRate(t *testing.T) {
	repo := &fakeOrderRepo{}
	svc := NewOrderService(repo, nil)
	for _, bad := range []float64{-1, 30.5, math.NaN()} {
		if err := svc.SetTaxRate(context.Background(), 1, 2, bad); !errors.Is(err, ErrTaxRate) {
			t.Errorf("%v: want ErrTaxRate, got %v", bad, err)
		}
	}
	if err := svc.SetTaxRate(context.Background(), 1, 2, 8.87549); err != nil || repo.setRates[0] != 8.875 {
		t.Fatalf("set: %v %v", err, repo.setRates)
	}
}

func (f *fakeOrderRepo) ReverseSale(context.Context, int, int, domain.User, domain.SaleReversal) (domain.SaleReversal, error) {
	panic("unexpected ReverseSale call")
}

func TestPOSUsesEachBusinessDateAtTheSameInstant(t *testing.T) {
	repo := &fakeOrderRepo{}
	svc := NewOrderService(repo, time.UTC)
	svc.now = func() time.Time { return time.Date(2026, 3, 8, 6, 15, 0, 0, time.UTC) }
	for _, tc := range []struct {
		zone, date string
	}{
		{"America/New_York", "2026-03-08"},
		{"America/Chicago", "2026-03-08"},
		{"America/Denver", "2026-03-07"},
		{"America/Phoenix", "2026-03-07"},
		{"America/Los_Angeles", "2026-03-07"},
		{"America/Anchorage", "2026-03-07"},
		{"Pacific/Honolulu", "2026-03-07"},
	} {
		ctx := config.WithBusinessLocation(context.Background(), tc.zone)
		order := validOrder()
		order.OrderDate = time.Time{}
		o, err := svc.CreateSale(ctx, order, SaleInput{
			Payments: []PaymentInput{{Method: domain.PayCash, Amount: 10}},
		}, domain.User{ID: 1})
		if err != nil {
			t.Fatal(err)
		}
		if o.OrderDate.Format(time.DateOnly) != tc.date || repo.saleDay.Format(time.DateOnly) != tc.date {
			t.Fatalf("%s: order %v, payment %v, want %s", tc.zone, o.OrderDate, repo.saleDay, tc.date)
		}
	}
}

func TestRegisterCashChange(t *testing.T) {
	repo := &fakeOrderRepo{}
	_, err := NewOrderService(repo, time.UTC).CreateSale(context.Background(), validOrder(), SaleInput{
		Payments: []PaymentInput{{Amount: 18.90, Method: "cash"}}, Tendered: 20,
	}, domain.User{ID: 4, Email: "cashier@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if p := repo.sales[0][0]; p.Amount != 18.90 || p.Note != "Cash handed over $20.00, change $1.10" {
		t.Fatalf("payment %+v", p)
	}
}

// A charged sale must carry today's business date in the workspace's time
// zone, also when that is not the UTC date (#546).
func TestCounterSaleDateUsesBusinessDate(t *testing.T) {
	svc := NewOrderService(&fakeOrderRepo{sameDay: true}, time.UTC)
	// 03:30 UTC on 16 Dec is 21:30 on 15 Dec in Chicago.
	svc.now = func() time.Time { return time.Date(2026, 12, 16, 3, 30, 0, 0, time.UTC) }
	ctx := config.WithBusinessLocation(context.Background(), "America/Chicago")
	sale := func(date string) error {
		o := validOrder()
		if date != "" {
			o.OrderDate, _ = time.Parse(time.DateOnly, date)
		}
		_, err := svc.CreateSale(ctx, o, SaleInput{Payments: []PaymentInput{{Method: domain.PayCash, Amount: 10}}}, domain.User{ID: 1})
		return err
	}
	for _, ok := range []string{"", "2026-12-15"} {
		if err := sale(ok); err != nil {
			t.Fatalf("date %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"2026-12-14", "2026-12-16"} {
		var de *SaleDateError
		if err := sale(bad); !errors.As(err, &de) || de.Today.Format(time.DateOnly) != "2026-12-15" || !strings.Contains(de.Error(), "Dec 15, 2026") {
			t.Fatalf("date %s: want date error naming today, got %v", bad, err)
		}
	}

	// An order that is not charged keeps any date.
	repo := &fakeOrderRepo{sameDay: true}
	o := validOrder()
	o.OrderDate = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	if _, err := NewOrderService(repo, time.UTC).CreateOrder(context.Background(), o); err != nil || len(repo.created) != 1 {
		t.Fatalf("unpaid order dated 30 Nov: %v", err)
	}
}
