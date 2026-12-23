package handlers

import (
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// How a sale sent again with its one-time key differs from the order the key
// placed: the receipt's ?again= value. "1" is no difference.
const (
	sentMore   = "more"   // items the order doesn't have
	sentFewer  = "fewer"  // not all of the order's items
	sentMixed  = "mixed"  // both
	sentUnpaid = "unpaid" // the same items, charged, but the order isn't paid
	sentTender = "tender" // the same items and amount, paid another way
	sentAmount = "amount" // the same items for another amount: a discount, say
	sentGone   = "gone"   // the order was cancelled or given back in full
	sentCheck  = "check"  // it could not be compared
)

// saleState is what has become of a recorded sale, as far as it decides what
// can still be done about it.
type saleState string

const (
	saleCancelled    saleState = "cancelled"
	saleGivenBack    saleState = "refunded or voided in full"
	saleUnpaid       saleState = "not paid"
	salePartPaid     saleState = "partly paid"
	saleVoidInvoice  saleState = "not paid, invoice voided"
	salePartRefunded saleState = "partly refunded"
	saleCharged      saleState = "charged at the till"
	saleInvoiced     saleState = "paid on its invoice"
	saleInvoicedOpen saleState = "paid on its invoice, not fulfilled"
)

func saleStateOf(o domain.Order) saleState {
	left := 0
	for _, it := range o.Items {
		left += it.Quantity - it.Reversed
	}
	paid, _ := paymentState(o.Total, o.Paid())
	switch {
	case o.Status == domain.OrderStatusCancelled:
		return saleCancelled
	case len(o.Reversals) > 0 && left == 0:
		return saleGivenBack
	case paid != "paid" && o.InvoiceVoid:
		return saleVoidInvoice
	case paid == "unpaid":
		return saleUnpaid
	case paid == "partial":
		return salePartPaid
	case len(o.Reversals) > 0:
		return salePartRefunded
	case o.SalePosted || len(o.Payments) == 0:
		// Its payments are in the sale's journal: they can't be changed on
		// the invoice, only refunded or voided.
		return saleCharged
	case o.Status != domain.OrderStatusFulfilled:
		return saleInvoicedOpen
	}
	return saleInvoiced
}

// receiptWarning says how what was just sent (sent) differs from order o, and
// what to do about it, or nil when there is nothing to say. manager is an
// owner or admin; canRefund is whether the refund form is on this page. It
// only names things this person can do from here: TestReceiptWarningActions
// does each of them, in every state.
func receiptWarning(o domain.Order, sent string, manager, canRefund bool) *render.ReceiptWarning {
	state := saleStateOf(o)
	w := &render.ReceiptWarning{}
	say := func(s string) { w.Text = append(w.Text, s) }
	switch sent {
	case sentMore, sentFewer, sentMixed, sentUnpaid, sentTender, sentAmount, sentGone, sentCheck:
	default:
		return nil
	}

	// The order holds nothing any more, whatever was sent.
	const newSale = "If the customer is taking it, ring it up as a new sale."
	switch state {
	case saleCancelled:
		w.Title = o.Code() + " was cancelled, so what you just rang up is not recorded."
		say(newSale)
		return w
	case saleGivenBack:
		w.Title = o.Code() + " was refunded or voided, so what you just rang up is not recorded."
		say(newSale)
		return w
	case saleVoidInvoice:
		if o.Status == domain.OrderStatusOpen {
			w.Title = o.Code() + " can’t be paid: its invoice was voided."
			say("Cancel the order, then ring it up as a new sale.")
			w.Href, w.Link = fmt.Sprintf("/orders?id=%d", o.ID), "Open "+o.Code()
			return w
		}
	}
	paid := state != saleUnpaid && state != salePartPaid && state != saleVoidInvoice
	switch {
	case sent == sentGone, sent == sentUnpaid && paid:
		return nil // settled since
	case (sent == sentTender || sent == sentAmount) && !paid:
		sent = sentUnpaid // its payment was removed since
	}

	switch sent {
	case sentMore:
		w.Title = "Some of what you just rang up was not recorded."
	case sentFewer:
		w.Title = o.Code() + " has more on it than you just rang up."
	case sentMixed:
		w.Title = o.Code() + " is not the same as what you just rang up."
	case sentTender, sentAmount:
		w.Title = o.Code() + " was recorded as paid differently."
	case sentCheck:
		w.Title = o.Code() + " was already recorded."
	case sentUnpaid:
		w.Title = "Already on " + o.Code() + ", not paid."
		if state == salePartPaid {
			w.Title = "Already on " + o.Code() + ", not fully paid."
		}
		say("Don’t ring it up again.")
	}

	// The items.
	if sent == sentMore || sent == sentMixed {
		say("Ring up what is missing from " + o.Code() + " as a new sale.")
	}
	if sent == sentFewer || sent == sentMixed {
		say("Check " + o.Code() + " against what the customer is taking.")
		switch {
		case !paid:
		case canRefund:
			say("Refund what they are not taking with Refund or void below.")
		case manager && state == saleInvoicedOpen:
			say("To refund what they are not taking, mark the order fulfilled, then use Refund or void on its receipt.")
			w.Href, w.Link = fmt.Sprintf("/orders?id=%d", o.ID), "Open "+o.Code()
		case !manager:
			say("Ask an owner or admin to refund what they are not taking.")
		}
	}

	// The money.
	if !paid {
		say(fmt.Sprintf("%s of %s is recorded as paid.", render.USD(o.Paid()), render.USD(o.Total)))
		switch {
		case state == saleVoidInvoice:
			say("Its invoice was voided, so no payment can be recorded on it.")
		case o.InvoiceID != 0:
			say("If you took money for it, record the payment on its invoice.")
			w.Href, w.Link = fmt.Sprintf("/invoices?id=%d", o.InvoiceID), "Open "+domain.Invoice{Number: o.InvoiceNumber}.Code()
		default:
			say("If you took money for it, open the order, create its invoice and record the payment there.")
			w.Href, w.Link = fmt.Sprintf("/orders?id=%d", o.ID), "Open "+o.Code()
		}
		return w
	}
	var ways []string
	for _, p := range o.Payments {
		ways = append(ways, domain.PaymentMethodLabel(p.Method)+", "+render.USD(p.Amount))
	}
	recorded := "Recorded as " + strings.Join(ways, " and ") + "."
	if len(ways) == 0 {
		recorded = "Recorded with nothing to pay."
	}
	if state == salePartRefunded {
		recorded += " Part of it was refunded since."
	}
	say(recorded)
	if sent != sentTender && sent != sentAmount {
		say("Check the amount you took against it.")
		return w
	}
	const really = " as it was really paid."
	// Another payment method can be put right on the invoice of a sale that
	// was paid there. Another amount can't: the order's total stays.
	onInvoice := sent == sentTender && (state == saleInvoiced || state == saleInvoicedOpen)
	switch {
	case onInvoice && manager:
		say("If that is wrong, correct the payment on its invoice.")
		w.Href, w.Link = fmt.Sprintf("/invoices?id=%d", o.InvoiceID), "Open "+domain.Invoice{Number: o.InvoiceNumber}.Code()
	case onInvoice:
		say("If that is wrong, ask an owner or admin to correct the payment on its invoice.")
	case state == salePartRefunded && canRefund:
		say("If that is wrong, refund the rest with Refund or void below, then ring up what the customer kept" + really)
	case state == salePartRefunded:
		say("If that is wrong, ask an owner or admin to refund the rest, then ring up what the customer kept" + really)
	case canRefund:
		say("If that is wrong, use Refund or void below, then ring it up again" + really)
	case manager && state == saleInvoicedOpen:
		say("If that is wrong, mark the order fulfilled, use Refund or void on its receipt, then ring it up again" + really)
		w.Href, w.Link = fmt.Sprintf("/orders?id=%d", o.ID), "Open "+o.Code()
	default:
		say("If that is wrong, ask an owner or admin to refund it, then ring it up again" + really)
	}
	say("If the customer paid twice, give the second payment back.")
	return w
}
