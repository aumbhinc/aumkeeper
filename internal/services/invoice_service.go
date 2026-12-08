package services

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// InvoiceTermsDays is how long after issue an invoice is due when the
// workspace's own terms can't be looked up.
const InvoiceTermsDays = 30

var (
	// ErrInvoiceCancelledOrder: cancelled orders cannot be invoiced.
	ErrInvoiceCancelledOrder = errors.New("a cancelled order cannot be invoiced")
	// ErrAlreadyInvoiced: the order already has an invoice.
	ErrAlreadyInvoiced = errors.New("this order already has an invoice")
	// ErrInvoiceStatus: only unpaid invoices can be marked paid or voided.
	ErrInvoiceStatus = errors.New("only unpaid invoices can be marked paid or voided")
)

type InvoiceService struct {
	repo  repository.InvoiceRepository
	loc   *time.Location
	now   func() time.Time
	terms func(ctx context.Context, workspaceID int) (int, error)
}

// UseTerms sets where a workspace's payment terms (days until due) come
// from, e.g. SettingsService.InvoiceTermsDays.
func (s *InvoiceService) UseTerms(terms func(ctx context.Context, workspaceID int) (int, error)) {
	s.terms = terms
}

func (s *InvoiceService) termsDays(ctx context.Context, workspaceID int) (int, error) {
	if s.terms == nil {
		return InvoiceTermsDays, nil
	}
	return s.terms(ctx, workspaceID)
}

func NewInvoiceService(repo repository.InvoiceRepository, loc *time.Location) *InvoiceService {
	if loc == nil {
		loc = time.UTC
	}
	return &InvoiceService{repo: repo, loc: loc, now: time.Now}
}

// Today is the current date in the service's time zone, as a date-only
// value (midnight UTC), comparable with invoice dates.
func (s *InvoiceService) Today() time.Time {
	y, m, d := s.now().In(s.loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// CreateInvoice issues an invoice for an order today, due after the
// workspace's payment terms. repository.ErrNotFound for an unknown order.
func (s *InvoiceService) CreateInvoice(ctx context.Context, workspaceID, orderID int) (domain.Invoice, error) {
	if workspaceID <= 0 {
		return domain.Invoice{}, ErrNoWorkspace
	}
	days, err := s.termsDays(ctx, workspaceID)
	if err != nil {
		return domain.Invoice{}, err
	}
	today := s.Today()
	inv, err := s.repo.Create(ctx, workspaceID, orderID, today, today.AddDate(0, 0, days))
	switch {
	case errors.Is(err, repository.ErrOrderCancelled):
		return domain.Invoice{}, ErrInvoiceCancelledOrder
	case errors.Is(err, repository.ErrDuplicate):
		return domain.Invoice{}, ErrAlreadyInvoiced
	}
	return inv, err
}

// ListInvoices returns a workspace's most recent invoices, newest first.
func (s *InvoiceService) ListInvoices(ctx context.Context, workspaceID int) ([]domain.Invoice, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID, 200)
}

// SetInvoiceStatus marks an unpaid invoice paid (today) or void.
// repository.ErrNotFound for an unknown invoice.
func (s *InvoiceService) SetInvoiceStatus(ctx context.Context, workspaceID, invoiceID int, status string) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	if status != domain.InvoiceStatusPaid && status != domain.InvoiceStatusVoid {
		return ErrInvoiceStatus
	}
	err := s.repo.SetStatus(ctx, workspaceID, invoiceID, status, s.Today())
	if errors.Is(err, repository.ErrStatusChange) {
		return ErrInvoiceStatus
	}
	return err
}
