package services

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// PaymentInput is a payment being recorded against an invoice.
type PaymentInput struct {
	Amount    float64
	PaidOn    time.Time // date only; zero means today
	Method    string    // a domain.PaymentMethods key
	Reference string
	Note      string
	// RequestKey is the form's one-time key: the same key twice records one
	// payment. It is required: the repository skips the repeat check for an
	// empty key, so a payment without one is refused before anything is
	// written (#567), as a counter sale without its key is.
	RequestKey string
}

// PaymentErrors maps payment form fields to messages.
type PaymentErrors map[string]string

func (e PaymentErrors) Error() string { return "the payment is not valid" }

var (
	// ErrInvoiceClosed is returned for payments on a paid or void invoice.
	ErrInvoiceClosed = errors.New("this invoice is already paid or void")
	// ErrPaymentNotFound is returned for an unknown payment.
	ErrPaymentNotFound = errors.New("payment not found")
)

func paymentMethodKeys() []string {
	keys := make([]string, len(domain.PaymentMethods))
	for i, m := range domain.PaymentMethods {
		keys[i] = m.Key
	}
	return keys
}

// RecordPayment records money received against an unpaid invoice: all of
// the balance, or part of it, by any method. Once payments add up to the
// amount the invoice is paid. Form problems come back as PaymentErrors.
func (s *InvoiceService) RecordPayment(ctx context.Context, workspaceID, invoiceID int, by domain.User, in PaymentInput) (domain.Invoice, error) {
	if workspaceID <= 0 {
		return domain.Invoice{}, ErrNoWorkspace
	}
	errs := PaymentErrors{}
	today := s.Today(ctx)
	amount := math.Round(in.Amount*100) / 100
	if amount <= 0 || math.IsNaN(amount) || amount > 1e9 {
		errs["amount"] = "Enter the amount received."
	}
	paidOn := in.PaidOn
	if paidOn.IsZero() {
		paidOn = today
	}
	if paidOn.After(today) || paidOn.Year() < 2000 {
		errs["paid_on"] = "Enter the day the money was received (not in the future)."
	}
	if !slices.Contains(paymentMethodKeys(), in.Method) {
		errs["method"] = "Choose how they paid."
	}
	ref := strings.Join(strings.Fields(in.Reference), " ")
	if utf8.RuneCountInString(ref) > 100 {
		errs["reference"] = "Keep the reference under 100 characters."
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > 500 {
		errs["note"] = "Keep the note under 500 characters."
	}
	if !validInvoicePaymentKey(in.RequestKey) {
		errs["request_key"] = "This form expired. Reload the page and try again."
	}
	if len(errs) > 0 {
		return domain.Invoice{}, errs
	}
	inv, err := s.repo.AddPayment(ctx, workspaceID, invoiceID, domain.InvoicePayment{
		PaidOn: paidOn, Amount: amount, Method: in.Method, Reference: ref, Note: note, RecordedBy: by.Email, RequestKey: in.RequestKey,
	}, by.ID)
	switch {
	case errors.Is(err, repository.ErrStatusChange):
		return domain.Invoice{}, ErrInvoiceClosed
	case errors.Is(err, repository.ErrPaymentKeyChanged):
		return domain.Invoice{}, PaymentErrors{"request_key_used": "This form was already used for a different payment."}
	case errors.Is(err, repository.ErrPaymentKey):
		return domain.Invoice{}, PaymentErrors{"request_key": "This form expired. Reload the page and try again."}
	case errors.Is(err, repository.ErrOverpayment):
		return domain.Invoice{}, PaymentErrors{"amount": "That's more than the balance due. Enter the balance or less."}
	}
	return inv, err
}

// RemovePayment deletes a payment recorded by mistake. A paid invoice
// becomes unpaid again.
func (s *InvoiceService) RemovePayment(ctx context.Context, workspaceID, invoiceID, paymentID int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	err := s.repo.DeletePayment(ctx, workspaceID, invoiceID, paymentID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ErrPaymentNotFound
	case errors.Is(err, repository.ErrStatusChange):
		return ErrInvoiceClosed
	}
	return err
}

// ParseAmount reads a money amount typed by a person: "1,250.50" or
// "$40". It returns 0 when it can't.
func ParseAmount(s string) float64 {
	s = strings.NewReplacer("$", "", ",", "", " ", "").Replace(strings.TrimSpace(s))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// validInvoicePaymentKey accepts a 16 to 64 character key of letters, digits,
// dashes and underscores, like the stock receipt form's.
func validInvoicePaymentKey(k string) bool {
	if len(k) < 16 || len(k) > 64 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
