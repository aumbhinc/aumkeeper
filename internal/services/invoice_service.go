package services

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// InvoiceTermsDays is how long after issue an invoice is due. Fulfilling
// an order that has none issues it on the same terms (#1662).
const InvoiceTermsDays = repository.InvoiceTermsDays

var (
	// ErrInvoiceCancelledOrder: cancelled orders cannot be invoiced.
	ErrInvoiceCancelledOrder = errors.New("a cancelled order cannot be invoiced")
	// ErrAlreadyInvoiced: the order already has an invoice.
	ErrAlreadyInvoiced = errors.New("this order already has an invoice")
	// ErrInvoiceStatus: only unpaid invoices can be marked paid or voided.
	ErrInvoiceStatus = errors.New("only unpaid invoices can be marked paid or voided")

	// ErrInvoiceDates: the dates are missing, in the wrong order or the
	// issue date is in the future.
	ErrInvoiceDates = errors.New("an invoice's issue date can't be in the future or after its due date")

	// ErrInvoiceHasPayments is returned when voiding an invoice that has
	// payments: remove them first.
	ErrInvoiceHasPayments = errors.New("this invoice has payments; remove them before voiding it")
)

type InvoiceService struct {
	repo repository.InvoiceRepository
	loc  *time.Location
	now  func() time.Time
}

func NewInvoiceService(repo repository.InvoiceRepository, loc *time.Location) *InvoiceService {
	if loc == nil {
		loc = time.UTC
	}
	return &InvoiceService{repo: repo, loc: loc, now: time.Now}
}

// Today is the current date in the service's time zone, as a date-only
// value (midnight UTC), comparable with invoice dates.
func (s *InvoiceService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// CreateInvoice issues an invoice for an order today, due in
// InvoiceTermsDays. repository.ErrNotFound for an unknown order.
func (s *InvoiceService) CreateInvoice(ctx context.Context, workspaceID, orderID int) (domain.Invoice, error) {
	if workspaceID <= 0 {
		return domain.Invoice{}, ErrNoWorkspace
	}
	today := s.Today(ctx)
	inv, err := s.repo.Create(ctx, workspaceID, orderID, today, today.AddDate(0, 0, InvoiceTermsDays))
	switch {
	case errors.Is(err, repository.ErrOrderCancelled):
		return domain.Invoice{}, ErrInvoiceCancelledOrder
	case errors.Is(err, repository.ErrDuplicate):
		return domain.Invoice{}, ErrAlreadyInvoiced
	}
	return inv, err
}

// ListInvoices returns a workspace's unpaid invoices of any age and its most
// recent ones, newest first. Invoices named by include are listed too, so one
// invoice can be opened however old it is.
func (s *InvoiceService) ListInvoices(ctx context.Context, workspaceID int, include ...int) ([]domain.Invoice, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID, 200, include...)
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
	err := s.repo.SetStatus(ctx, workspaceID, invoiceID, status, s.Today(ctx))
	switch {
	case errors.Is(err, repository.ErrStatusChange):
		return ErrInvoiceStatus
	case errors.Is(err, repository.ErrHasPayments):
		return ErrInvoiceHasPayments
	}
	return err
}

// SetInvoiceDates changes when an unpaid invoice was issued and is due, for
// an order older than the day it was invoiced. Repository errors that name
// the reason pass through.
func (s *InvoiceService) SetInvoiceDates(ctx context.Context, workspaceID, invoiceID int, issue, due time.Time, by domain.User) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	if issue.IsZero() || due.IsZero() || due.Before(issue) || issue.After(s.Today(ctx)) || due.After(issue.AddDate(5, 0, 0)) {
		return ErrInvoiceDates
	}
	return s.repo.SetDates(ctx, workspaceID, invoiceID, issue, due, by.ID)
}

// Location is the time zone invoice dates are read in.
func (s *InvoiceService) Location() *time.Location {
	if s == nil || s.loc == nil {
		return time.UTC
	}
	return s.loc
}

// InvoiceMailSource adapts InvoiceService for invoicemail.Mailer.
type InvoiceMailSource struct{ *InvoiceService }

// PDF renders one invoice for an email attachment.
func (s InvoiceMailSource) PDF(ctx context.Context, workspaceID, invoiceID int, business string) (string, []byte, error) {
	doc, err := s.InvoicePDF(ctx, workspaceID, invoiceID, business)
	return doc.FileName, doc.PDF, err
}
