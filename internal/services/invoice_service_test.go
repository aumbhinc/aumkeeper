package services

import (
	"cmp"
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeInvoiceRepo struct {
	err        error
	issue, due time.Time
	status     string
	paidOn     time.Time
	createdFor int
	payment    domain.InvoicePayment
	deleted    int
}

func (f *fakeInvoiceRepo) AddPayment(_ context.Context, _, id int, p domain.InvoicePayment, _ int) (domain.Invoice, error) {
	if f.err != nil {
		return domain.Invoice{}, f.err
	}
	f.payment = p
	return domain.Invoice{ID: id, Status: "unpaid", AmountPaid: p.Amount}, nil
}

func (f *fakeInvoiceRepo) DeletePayment(_ context.Context, _, _, paymentID int) error {
	if f.err != nil {
		return f.err
	}
	f.deleted = paymentID
	return nil
}

func (f *fakeInvoiceRepo) Create(_ context.Context, _, orderID int, issue, due time.Time) (domain.Invoice, error) {
	if f.err != nil {
		return domain.Invoice{}, f.err
	}
	f.createdFor, f.issue, f.due = orderID, issue, due
	return domain.Invoice{ID: 1, Number: 1, OrderID: orderID, IssueDate: issue, DueDate: due, Status: "unpaid"}, nil
}

func (f *fakeInvoiceRepo) Locale(context.Context, int) (string, string, error) {
	return "US", "USD", nil
}
func (f *fakeInvoiceRepo) List(context.Context, int, int, ...int) ([]domain.Invoice, error) {
	return nil, nil
}

func (f *fakeInvoiceRepo) SetDates(_ context.Context, _, _ int, issue, due time.Time, _ int) error {
	if f.err != nil {
		return f.err
	}
	f.issue, f.due = issue, due
	return nil
}

func (f *fakeInvoiceRepo) SetStatus(_ context.Context, _, _ int, status string, paidOn time.Time) error {
	if f.err != nil {
		return f.err
	}
	f.status, f.paidOn = status, paidOn
	return nil
}

func fixedInvoiceService(repo *fakeInvoiceRepo) *InvoiceService {
	loc, _ := time.LoadLocation("America/Chicago")
	s := NewInvoiceService(repo, loc)
	// 03:00 UTC on Dec 7 is still Dec 6 in Chicago.
	s.now = func() time.Time { return time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC) }
	return s
}

func TestCreateInvoiceDates(t *testing.T) {
	repo := &fakeInvoiceRepo{}
	inv, err := fixedInvoiceService(repo).CreateInvoice(context.Background(), 1, 9)
	if err != nil {
		t.Fatal(err)
	}
	wantIssue := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	if repo.createdFor != 9 || !repo.issue.Equal(wantIssue) || !repo.due.Equal(wantIssue.AddDate(0, 0, 30)) {
		t.Fatalf("issue=%v due=%v order=%d", repo.issue, repo.due, repo.createdFor)
	}
	if inv.Code() != "INV-0001" {
		t.Fatalf("code %q", inv.Code())
	}
}

func TestCreateInvoiceErrors(t *testing.T) {
	for repoErr, want := range map[error]error{
		repository.ErrOrderCancelled: ErrInvoiceCancelledOrder,
		repository.ErrDuplicate:      ErrAlreadyInvoiced,
		repository.ErrNotFound:       repository.ErrNotFound,
	} {
		if _, err := fixedInvoiceService(&fakeInvoiceRepo{err: repoErr}).CreateInvoice(context.Background(), 1, 9); !errors.Is(err, want) {
			t.Errorf("%v: want %v, got %v", repoErr, want, err)
		}
	}
	if _, err := fixedInvoiceService(&fakeInvoiceRepo{}).CreateInvoice(context.Background(), 0, 9); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("no workspace: got %v", err)
	}
}

func TestSetInvoiceStatus(t *testing.T) {
	repo := &fakeInvoiceRepo{}
	svc := fixedInvoiceService(repo)
	for _, bad := range []string{"", "unpaid", "refunded"} {
		if err := svc.SetInvoiceStatus(context.Background(), 1, 3, bad); !errors.Is(err, ErrInvoiceStatus) {
			t.Errorf("%q: want ErrInvoiceStatus, got %v", bad, err)
		}
	}
	if err := svc.SetInvoiceStatus(context.Background(), 1, 3, "paid"); err != nil {
		t.Fatal(err)
	}
	if repo.status != "paid" || !repo.paidOn.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("status=%q paidOn=%v", repo.status, repo.paidOn)
	}
	if err := fixedInvoiceService(&fakeInvoiceRepo{err: repository.ErrStatusChange}).
		SetInvoiceStatus(context.Background(), 1, 3, "void"); !errors.Is(err, ErrInvoiceStatus) {
		t.Fatalf("already final: got %v", err)
	}
}

func TestInvoiceOverdue(t *testing.T) {
	due := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	inv := domain.Invoice{Status: "unpaid", DueDate: due}
	if inv.Overdue(due) || !inv.Overdue(due.AddDate(0, 0, 1)) {
		t.Fatal("unpaid invoice is overdue only after its due date")
	}
	inv.Status = "paid"
	if inv.Overdue(due.AddDate(1, 0, 0)) {
		t.Fatal("paid invoices are never overdue")
	}
}

// A payment form without its one-time key would skip the repository's
// repeat check, so a double tap or a retried request on flaky Wi-Fi could
// record the payment and its journal twice. It is refused before anything
// is written (#567).
func TestRecordPaymentRequiresOneTimeKey(t *testing.T) {
	repo := &fakeInvoiceRepo{}
	svc := fixedInvoiceService(repo)
	by := domain.User{ID: 3, Email: "ann@shop.test"}
	for _, key := range []string{"", "   "} {
		var pe PaymentErrors
		if _, err := svc.RecordPayment(context.Background(), 1, 7, by, PaymentInput{Amount: 5, Method: domain.PayCash, RequestKey: key}); !errors.As(err, &pe) || pe["request_key"] == "" {
			t.Errorf("key %q: %v, want a request_key error", key, err)
		}
	}
	if repo.payment != (domain.InvoicePayment{}) {
		t.Errorf("a payment without its key reached the repository: %+v", repo.payment)
	}
}

func TestRecordPaymentValidation(t *testing.T) {
	repo := &fakeInvoiceRepo{}
	svc := fixedInvoiceService(repo)
	ctx := context.Background()
	by := domain.User{ID: 3, Email: "ann@shop.test"}
	today := svc.Today(context.Background())

	_, err := svc.RecordPayment(ctx, 1, 7, by, PaymentInput{Amount: 25.555, Method: domain.PayCheck, Reference: "  #1042  ", RequestKey: "form-key-00000001"})
	if err != nil {
		t.Fatal(err)
	}
	if p := repo.payment; p.Amount != 25.56 || !p.PaidOn.Equal(today) || p.Reference != "#1042" || p.RecordedBy != "ann@shop.test" {
		t.Errorf("recorded %+v", p)
	}

	for name, in := range map[string]PaymentInput{
		"amount":      {Amount: 0, Method: domain.PayCash},
		"paid_on":     {Amount: 5, Method: domain.PayCash, PaidOn: today.AddDate(0, 0, 1)},
		"method":      {Amount: 5, Method: "barter"},
		"request_key": {Amount: 5, Method: domain.PayCash, RequestKey: "short"},
	} {
		in.RequestKey = cmp.Or(in.RequestKey, "form-key-00000002")
		var pe PaymentErrors
		if _, err := svc.RecordPayment(ctx, 1, 7, by, in); !errors.As(err, &pe) || pe[name] == "" {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := svc.RecordPayment(ctx, 1, 7, by, PaymentInput{Amount: 5, Method: domain.PayCash, RequestKey: "form-key-0000007a"}); err != nil || repo.payment.RequestKey != "form-key-0000007a" {
		t.Errorf("request key not passed on: %+v %v", repo.payment, err)
	}

	repo.err = repository.ErrOverpayment
	var pe PaymentErrors
	if _, err := svc.RecordPayment(ctx, 1, 7, by, PaymentInput{Amount: 999, Method: domain.PayCash, RequestKey: "form-key-00000003"}); !errors.As(err, &pe) || pe["amount"] == "" {
		t.Errorf("overpayment: %v", err)
	}
	repo.err = repository.ErrStatusChange
	if _, err := svc.RecordPayment(ctx, 1, 7, by, PaymentInput{Amount: 5, Method: domain.PayCash, RequestKey: "form-key-00000004"}); !errors.Is(err, ErrInvoiceClosed) {
		t.Errorf("closed invoice: %v", err)
	}
	if err := svc.RemovePayment(ctx, 1, 7, 9); !errors.Is(err, ErrInvoiceClosed) {
		t.Errorf("remove on void: %v", err)
	}
	repo.err = repository.ErrNotFound
	if err := svc.RemovePayment(ctx, 1, 7, 9); !errors.Is(err, ErrPaymentNotFound) {
		t.Errorf("remove missing: %v", err)
	}
	repo.err = repository.ErrHasPayments
	if err := svc.SetInvoiceStatus(ctx, 1, 7, domain.InvoiceStatusVoid); !errors.Is(err, ErrInvoiceHasPayments) {
		t.Errorf("void with payments: %v", err)
	}
}

func TestParseAmount(t *testing.T) {
	for in, want := range map[string]float64{"40": 40, "$1,250.50": 1250.5, " 12.5 ": 12.5, "12abc": 0, "": 0, "NaN": 0} {
		if got := ParseAmount(in); got != want {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}

func TestInvoiceBalance(t *testing.T) {
	inv := domain.Invoice{Amount: 100, AmountPaid: 33.33, Status: domain.InvoiceStatusUnpaid}
	if inv.Balance() != 66.67 || !inv.PartlyPaid() {
		t.Errorf("partly paid: %v %v", inv.Balance(), inv.PartlyPaid())
	}
	inv.Status = domain.InvoiceStatusPaid
	if inv.Balance() != 0 || inv.PartlyPaid() {
		t.Error("paid invoices owe nothing")
	}
}

func TestSetInvoiceDates(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		if s != "" && err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, c := range []struct {
		issue, due string
		ok         bool
	}{
		{"2026-10-29", "2027-01-25", true},
		{"2026-12-06", "2026-12-06", true}, // today in Chicago
		{"2026-12-07", "2027-01-06", false},
		{"2026-10-29", "2026-10-28", false},
		{"", "2027-01-25", false},
		{"2026-10-29", "", false},
		{"2026-10-29", "2099-01-01", false},
	} {
		repo := &fakeInvoiceRepo{}
		err := fixedInvoiceService(repo).SetInvoiceDates(context.Background(), 1, 9, day(c.issue), day(c.due), domain.User{})
		if (err == nil) != c.ok || (!c.ok && !errors.Is(err, ErrInvoiceDates)) {
			t.Errorf("%s to %s: %v", c.issue, c.due, err)
		}
		if c.ok && (!repo.issue.Equal(day(c.issue)) || !repo.due.Equal(day(c.due))) {
			t.Errorf("%s to %s saved as %v to %v", c.issue, c.due, repo.issue, repo.due)
		}
	}
}
