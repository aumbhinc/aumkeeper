package domain

import "time"

// PlanPaymentKind is money AumKeeper received for a plan order, or gave
// back (#938). Payments are recorded by staff by hand: Stripe billing stays
// off until the founder turns it on.
type PlanPaymentKind string

const (
	PlanPaymentReceived PlanPaymentKind = "payment"
	PlanPaymentRefund   PlanPaymentKind = "refund"
)

// PlanPaymentMethods are the ways money changes hands for a plan order.
var PlanPaymentMethods = []string{"cash", "check", "card", "bank_transfer", "other"}

// ValidPlanPaymentMethod reports whether m is one of PlanPaymentMethods.
func ValidPlanPaymentMethod(m string) bool {
	for _, v := range PlanPaymentMethods {
		if v == m {
			return true
		}
	}
	return false
}

// PlanPayment is one recorded payment or refund. Rows are never changed.
type PlanPayment struct {
	ID          int
	OrderID     int
	WorkspaceID int
	Kind        PlanPaymentKind
	AmountCents int
	Method      string
	Reference   string
	RecordedBy  string
	RecordedAt  time.Time
}

// PlanPaymentInput is a payment or refund that staff record.
type PlanPaymentInput struct {
	OrderID     int
	Kind        PlanPaymentKind
	AmountCents int
	// Periods is the number of billing periods paid for. The first payment
	// of an order fixes it (a launch offer always covers LaunchOfferMonths);
	// later payments repeat it or leave it 0.
	Periods   int
	Method    string
	Reference string
	// Key makes recording idempotent: a key is recorded at most once.
	Key        string
	RecordedBy string
}

// What refunding everything paid for an activated order does now
// (PlanOrder.FullRefund). The last three are refused.
const (
	FullRefundRestores  = "restores"  // puts back the subscription it replaced
	FullRefundEnds      = "ends"      // no subscription before it: the plan ends
	FullRefundUntracked = "untracked" // what it replaced was not kept
	FullRefundChanged   = "changed"   // the plan changed after the order
	FullRefundCard      = "card"      // it replaced a card plan Stripe may have ended
)

// PlanPaymentResult is the order after a payment or refund.
type PlanPaymentResult struct {
	Payment   PlanPayment
	Order     PlanOrder
	DueCents  int
	PaidCents int // received minus refunded
	// Duplicate: the key was already recorded and nothing changed.
	Duplicate bool
	// Activated: this payment covered the balance and started the plan.
	Activated bool
	// Reversed: this full refund put back the subscription the order replaced.
	Reversed bool
	// Ended: after the reversal no paid or trial days remain.
	Ended bool
	// PaidThrough is the business's in-person paid-through day afterwards.
	PaidThrough *time.Time
}

// BalanceCents is what is still owed on the order.
func (r PlanPaymentResult) BalanceCents() int { return max(0, r.DueCents-r.PaidCents) }

// PlanOrderDueCents is what an order costs in full: the start fee for a
// launch offer, otherwise its periods at the quoted rate. It is 0 while
// the number of periods is not known yet.
func PlanOrderDueCents(o PlanOrder) int {
	if o.LaunchOffer {
		return o.StartFeeCents
	}
	if o.PeriodsDue < 1 {
		return 0
	}
	return o.Rate.TotalCents(o.Locations) * o.PeriodsDue
}
