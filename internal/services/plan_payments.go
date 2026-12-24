package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// PaymentError is why a payment or refund was not recorded (#938). Its
// value is a short code the admin page turns back into a message.
type PaymentError string

func (e PaymentError) Error() string { return PaymentErrorMessage(string(e)) }

const (
	PayErrAmount     PaymentError = "amount"
	PayErrOverDue    PaymentError = "overdue"
	PayErrOverPaid   PaymentError = "overpaid"
	PayErrPeriods    PaymentError = "periods"
	PayErrMethod     PaymentError = "method"
	PayErrKind       PaymentError = "kind"
	PayErrClosed     PaymentError = "closed"
	PayErrSuperseded PaymentError = "superseded"
	PayErrUntracked  PaymentError = "untracked"
	PayErrCardPlan   PaymentError = "cardplan"
	PayErrForm       PaymentError = "form"
	PayErrChanged    PaymentError = "changed"
	PayErrOff        PaymentError = "off"
)

// PaymentErrorMessage is the admin-facing text for a PaymentError code.
func PaymentErrorMessage(code string) string {
	switch PaymentError(code) {
	case PayErrAmount:
		return "Enter an amount greater than $0.00, such as 69 or 34.50."
	case PayErrOverDue:
		return "That is more than the balance due. Nothing was recorded."
	case PayErrOverPaid:
		return "A refund can't be more than was paid for this order. Nothing was recorded."
	case PayErrPeriods:
		return "Enter 1 to 24 billing periods, the same number as this order's first payment."
	case PayErrMethod:
		return "Choose how the money was paid."
	case PayErrKind:
		return "Choose a payment or a refund."
	case PayErrClosed:
		return "That order can't take this entry: it is cancelled, refunded or already paid in full."
	case PayErrSuperseded:
		return "This plan has changed since the order was paid, for example by a later payment. Nothing was recorded. Refund the later order first, or record a partial refund."
	case PayErrUntracked:
		return "This order was activated before AumKeeper kept what an order replaces, so the earlier plan, locations, price and dates can't be put back. Nothing was recorded and the plan was not changed. A refund of less than the full amount can still be recorded."
	case PayErrCardPlan:
		return "This order replaced a card plan, which may have ended in Stripe since. Check it in Stripe first. Nothing was recorded and the plan was not changed. A refund of less than the full amount can still be recorded."
	case PayErrForm:
		return "This form was already used for another order. Reload the page and try again."
	case PayErrChanged:
		return "This form was already submitted with different details. The first entry was kept and nothing new was recorded. Check the order's history below, then use the form on this page."
	case PayErrOff:
		return "Payments can't be recorded right now."
	}
	return "That entry could not be recorded."
}

// maxPaymentCents caps one entry at $100,000.00 to catch typing slips.
const maxPaymentCents = 10_000_000

// WithPlanPayments turns on recording partial payments and refunds
// against plan orders (#938).
func (s *BillingService) WithPlanPayments(p repository.PlanPaymentRepository) *BillingService {
	s.payments = p
	return s
}

// PlanPaymentsEnabled reports whether payments can be recorded.
func (s *BillingService) PlanPaymentsEnabled() bool { return s.payments != nil }

// OrderPayments lists the payments and refunds of the given orders.
func (s *BillingService) OrderPayments(ctx context.Context, orderIDs []int) (map[int][]domain.PlanPayment, error) {
	if s.payments == nil {
		return map[int][]domain.PlanPayment{}, nil
	}
	return s.payments.ForOrders(ctx, orderIDs)
}

// RecordPlanPayment records money received for, or refunded from, a plan
// order. Only admins may call it (the caller checks IsAdmin). The owner
// who placed the order gets a receipt by email. Nothing is charged: Stripe
// billing stays off.
func (s *BillingService) RecordPlanPayment(ctx context.Context, admin domain.User, in domain.PlanPaymentInput) (domain.PlanPaymentResult, error) {
	if s.payments == nil {
		return domain.PlanPaymentResult{}, PayErrOff
	}
	in.Method = strings.TrimSpace(in.Method)
	in.Reference = strings.TrimSpace(in.Reference)
	in.Key = strings.TrimSpace(in.Key)
	in.RecordedBy = admin.Email
	switch {
	case in.Kind != domain.PlanPaymentReceived && in.Kind != domain.PlanPaymentRefund:
		return domain.PlanPaymentResult{}, PayErrKind
	case in.AmountCents <= 0 || in.AmountCents > maxPaymentCents:
		return domain.PlanPaymentResult{}, PayErrAmount
	case !domain.ValidPlanPaymentMethod(in.Method):
		return domain.PlanPaymentResult{}, PayErrMethod
	case in.Periods < 0 || in.Periods > 24:
		return domain.PlanPaymentResult{}, PayErrPeriods
	case in.Key == "" || len(in.Key) > 100:
		return domain.PlanPaymentResult{}, PayErrForm
	}
	in.Reference, _ = cutRunes(in.Reference, 200)
	t := s.now().UTC()
	today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	res, err := s.payments.Record(ctx, in, today)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return res, ErrOrderNotFound
	case errors.Is(err, repository.ErrPaymentOverBalance):
		return res, PayErrOverDue
	case errors.Is(err, repository.ErrRefundOverPaid):
		return res, PayErrOverPaid
	case errors.Is(err, repository.ErrPaymentPeriods):
		return res, PayErrPeriods
	case errors.Is(err, repository.ErrOrderClosed):
		return res, PayErrClosed
	case errors.Is(err, repository.ErrRefundSuperseded):
		return res, PayErrSuperseded
	case errors.Is(err, repository.ErrRefundUntracked):
		return res, PayErrUntracked
	case errors.Is(err, repository.ErrRefundCardPlan):
		return res, PayErrCardPlan
	case errors.Is(err, repository.ErrPaymentKeyReused):
		return res, PayErrForm
	case errors.Is(err, repository.ErrPlanPaymentKeyChanged):
		return res, PayErrChanged
	case err != nil:
		return res, err
	}
	if res.Duplicate {
		return res, nil
	}
	log.Printf("💵 plan order %d: %s of %d cents recorded by %s (paid %d of %d, activated=%t, reversed=%t)",
		in.OrderID, in.Kind, in.AmountCents, admin.Email, res.PaidCents, res.DueCents, res.Activated, res.Reversed)
	s.sendPaymentReceipt(ctx, res)
	return res, nil
}

// PaymentReceiptNumber identifies one payment or refund on its invoice.
func PaymentReceiptNumber(o domain.PlanOrder, p domain.PlanPayment) string {
	return fmt.Sprintf("%s-%d", InvoiceNumber(o), p.ID)
}

// sendPaymentReceipt emails the owner who placed the order. Failures are
// only logged: the entry is recorded either way.
func (s *BillingService) sendPaymentReceipt(ctx context.Context, res domain.PlanPaymentResult) {
	o, p := res.Order, res.Payment
	if s.mail == nil || strings.TrimSpace(o.CreatedByEmail) == "" {
		return
	}
	name := o.Plan
	if plan, ok := domain.PlanByKey(o.Plan); ok {
		name = plan.Name
	}
	usd := func(c int) string { return render.USD(domain.Dollars(int64(c))) }
	amount := usd(p.AmountCents)
	headline, label, subject := "Payment received. Thank you.", "Amount paid:", fmt.Sprintf("Receipt for %s: %s paid, AumKeeper %s", InvoiceNumber(o), amount, name)
	if p.Kind == domain.PlanPaymentRefund {
		headline, label, subject = "Refund issued.", "Refunded:", fmt.Sprintf("Refund for %s: %s returned, AumKeeper %s", InvoiceNumber(o), amount, name)
	}
	var status string
	switch {
	case res.Reversed && res.Ended:
		status = "This order was refunded in full and your paid plan has ended."
	case res.Reversed && res.PaidThrough != nil:
		status = fmt.Sprintf("This order was refunded in full. Your plan stays active until %s (inclusive), from earlier payments.",
			res.PaidThrough.Format("2 Jan 2006"))
	case res.Reversed:
		status = "This order was refunded in full. Your business is back on the trial or plan it had before."
	case p.Kind == domain.PlanPaymentRefund:
		status = "Your plan dates are unchanged."
	case res.Activated && res.PaidThrough != nil:
		status = fmt.Sprintf("Paid in full. Your plan is active until %s (inclusive).", res.PaidThrough.Format("2 Jan 2006"))
	default:
		status = fmt.Sprintf("Balance due: %s. Your plan starts once the balance is paid.", usd(res.BalanceCents()))
	}
	body := fmt.Sprintf(`%s

Receipt:       %s
Invoice:       %s
Business:      %s
Plan:          %s
%-14s %s
Paid so far:   %s of %s

%s

See your billing page:
%s/billing

Questions? Reply to this email.
`, headline, PaymentReceiptNumber(o, p), InvoiceNumber(o), o.WorkspaceName, name, label, amount,
		usd(res.PaidCents), usd(res.DueCents), status, s.cfg.BaseURL)
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyTimeout)
	defer cancel()
	if err := s.mail.Send(mctx, mailer.Message{
		To:       o.CreatedByEmail,
		Subject:  subject,
		Body:     body,
		FromName: "AumKeeper",
		ReplyTo:  s.cfg.SalesEmail,
	}); err != nil {
		log.Printf("❌ plan order %d: payment receipt email failed: %v", o.ID, err)
	}
}
