package services

import (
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
}

func (f *fakeInvoiceRepo) Create(_ context.Context, _, orderID int, issue, due time.Time) (domain.Invoice, error) {
	if f.err != nil {
		return domain.Invoice{}, f.err
	}
	f.createdFor, f.issue, f.due = orderID, issue, due
	return domain.Invoice{ID: 1, Number: 1, OrderID: orderID, IssueDate: issue, DueDate: due, Status: "unpaid"}, nil
}

func (f *fakeInvoiceRepo) List(context.Context, int, int) ([]domain.Invoice, error) { return nil, nil }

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

func TestCreateInvoiceUsesWorkspaceTerms(t *testing.T) {
	repo := &fakeInvoiceRepo{}
	s := fixedInvoiceService(repo)
	s.UseTerms(func(_ context.Context, ws int) (int, error) {
		if ws != 1 {
			t.Errorf("terms looked up for workspace %d", ws)
		}
		return 0, nil // due on receipt
	})
	if _, err := s.CreateInvoice(context.Background(), 1, 9); err != nil {
		t.Fatal(err)
	}
	if !repo.due.Equal(repo.issue) {
		t.Fatalf("due %v, want same day as issue %v", repo.due, repo.issue)
	}

	boom := errors.New("boom")
	s.UseTerms(func(context.Context, int) (int, error) { return 0, boom })
	if _, err := s.CreateInvoice(context.Background(), 1, 9); !errors.Is(err, boom) {
		t.Fatalf("got %v, want terms lookup error", err)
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
