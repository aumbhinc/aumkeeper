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

// receiptViewer is what the person reading the receipt can do about it.
type receiptViewer struct {
	Manager    bool // an owner or admin, who may refund, void and undo payments
	RefundForm bool // Refund or void is on this page
	SameDay    bool // the sale is dated today, so it can still be voided
}

// restock must be ticked for a refund to put the items back: rung up again, or
// back on the shelf, they would otherwise leave stock twice.
const restock = " with “Put returned items back in stock” ticked"

// notMade is the same for a made-to-order dish, which has no stock: without
// it, ringing the dish up again counts its food cost twice.
const notMade = " with “This food wasn’t made, or this only corrects the record” ticked"

// putBack is the box or boxes to tick when what o sold is given back.
func putBack(o domain.Order) string {
	dishes := 0
	for _, item := range o.Items {
		if item.MadeToOrder {
			dishes++
		}
	}
	switch dishes {
	case 0:
		return restock
	case len(o.Items):
		return notMade
	}
	return " with the box under each item ticked"
}

// correctsOnly goes with a void or refund that puts right how a sale was
// recorded: its review names money to return that was perhaps never taken.
const correctsOnly = "This only corrects the record. Give money back only if you really took it that way."

// undoSale is how the whole of a recorded sale is taken back from state, and
// whether only an owner or admin may, with the page it starts on ("" for the
// receipt itself). It is "" where the app has no way.
func undoSale(o domain.Order, state saleState, v receiptViewer) (steps string, managers bool, page string) {
	on := "on its receipt"
	if v.RefundForm {
		on = "below"
	}
	back := "void it " + on
	if !v.SameDay || len(o.Reversals) > 0 {
		back = "refund all of it " + on + putBack(o)
		if len(o.Reversals) > 0 {
			back = "refund the rest " + on + putBack(o)
		}
	}
	open := o.Status == domain.OrderStatusOpen
	switch state {
	case saleVoidInvoice:
		if open {
			return "cancel the order", false, "order"
		}
		return "", false, ""
	case saleUnpaid, salePartPaid:
		switch {
		case open && o.InvoiceID == 0:
			return "cancel the order", false, "order"
		case open && state == saleUnpaid:
			return "void its invoice and cancel the order", true, "invoice"
		case open:
			return "remove the payments on its invoice, void its invoice and cancel the order", true, "invoice"
		}
		return "", false, "" // only a payment nobody made would open it to a void
	case saleInvoicedOpen:
		return "mark the order fulfilled and " + back, true, "order"
	}
	return back, true, ""
}

// receiptWarning says how what was just sent (sent) differs from order o, and
// what to do about it, or nil when there is nothing to say. Followed to the
// letter, it leaves the books, stock and money as one sale of what the
// customer is taking: TestReceiptWarningActions does so in every state.
func receiptWarning(o domain.Order, sent string, v receiptViewer) *render.ReceiptWarning {
	switch sent {
	case sentMore, sentFewer, sentMixed, sentUnpaid, sentTender, sentAmount, sentGone, sentCheck:
	default:
		return nil
	}
	state, code := saleStateOf(o), o.Code()
	w := &render.ReceiptWarning{}
	say := func(s string) { w.Text = append(w.Text, s) }
	link := func(page string) {
		switch page {
		case "order":
			w.Href, w.Link = fmt.Sprintf("/orders?id=%d", o.ID), "Open "+code
		case "invoice":
			w.Href, w.Link = fmt.Sprintf("/invoices?id=%d", o.InvoiceID), "Open "+domain.Invoice{Number: o.InvoiceNumber}.Code()
		}
	}
	// act says to do steps, or to have them done, and links to where.
	act := func(when, steps string, managers bool, page, then string) {
		if managers && !v.Manager {
			steps = "ask an owner or admin to " + steps
		} else {
			link(page)
		}
		line := when + steps + then + "."
		say(strings.ToUpper(line[:1]) + line[1:])
	}

	// The order holds nothing any more, or can't be paid, whatever was sent.
	steps, managers, page := undoSale(o, state, v)
	switch {
	case state == saleCancelled || state == saleGivenBack:
		how := " was cancelled"
		if state == saleGivenBack {
			how = " was refunded or voided"
		}
		w.Title = code + how + ", so what you just rang up is not recorded."
		say("If the customer is taking it, ring it up as a new sale.")
		return w
	case state == saleVoidInvoice && steps != "":
		w.Title = code + " can’t be paid: its invoice was voided."
		act("", steps, managers, page, ", then ring it up as a new sale")
		return w
	}
	paid := state != saleUnpaid && state != salePartPaid && state != saleVoidInvoice
	switch {
	case sent == sentGone, sent == sentUnpaid && paid:
		return nil // settled since
	case sent == sentTender && !paid:
		sent = sentUnpaid // its payment was removed since
	}

	switch sent {
	case sentMore:
		w.Title = "Some of what you just rang up was not recorded."
	case sentFewer:
		w.Title = code + " has more on it than you just rang up."
	case sentMixed:
		w.Title = code + " is not the same as what you just rang up."
	case sentTender, sentAmount:
		w.Title = code + " was recorded as paid differently."
		if !paid {
			w.Title = code + " was recorded for another amount, and is not paid."
		}
	case sentCheck:
		w.Title = code + " was already recorded."
	case sentUnpaid:
		w.Title = "Already on " + code + ", not paid."
		if state == salePartPaid {
			w.Title = "Already on " + code + ", not fully paid."
		}
		say("Don’t ring it up again.")
	}

	// What is recorded.
	if paid {
		var ways []string
		for _, p := range o.Payments {
			ways = append(ways, domain.PaymentMethodLabel(p.Method)+", "+render.USD(p.Amount))
		}
		if len(ways) == 0 {
			ways = []string{"nothing to pay"}
		}
		line := "Recorded as " + strings.Join(ways, " and ") + "."
		if state == salePartRefunded {
			line += " Part of it was refunded since."
		}
		say(line)
	} else {
		say(fmt.Sprintf("%s of %s is recorded as paid.", render.USD(o.Paid()), render.USD(o.Total)))
	}
	if state == saleVoidInvoice {
		say("Its invoice was voided and its items have left stock, so AumKeeper can’t take a payment or put it right here. Send us its number with Send feedback.")
		return w
	}

	// What to do. A sale that has to change is taken back whole and rung up
	// again, except that items can be refunded from one that is paid.
	const (
		again  = ", then ring it up again as it was really paid"
		taking = ", then ring up what the customer is taking as it was really paid"
	)
	switch {
	case sent == sentCheck && paid:
		say("Check the amount you took against it.")
	case state == salePartRefunded:
		when := ""
		if sent == sentTender || sent == sentAmount {
			when = "if that is wrong, "
		}
		act(when, steps, managers, page, taking)
		say(correctsOnly)
	case !paid && steps == "" && (sent == sentFewer || sent == sentMixed || sent == sentAmount):
		if sent == sentMixed {
			say("Ring up what is missing from " + code + " as a new sale.")
		}
		say("Don’t record any payment you didn’t take. AumKeeper can’t change " + code + " now that it’s handed over.")
		on := "Record only what the customer really paid on its invoice"
		link("invoice")
		if o.InvoiceID == 0 {
			on = "Create its invoice and record on it only what the customer really paid"
			link("order")
		}
		say(on + ", and send us its number with Send feedback.")
	case !paid && (sent == sentFewer || sent == sentMixed || sent == sentAmount):
		act("", steps, managers, page, taking)
	case !paid: // more, unpaid, check: the order stands
		if sent == sentMore {
			say("Ring up what is missing from " + code + " as a new sale.")
		}
		if o.InvoiceID != 0 {
			act("if you took money for "+code+", ", "record the balance on its invoice", false, "invoice", "")
		} else {
			act("if you took money for "+code+", ", "create its invoice and record the balance on it", false, "order", "")
		}
	case sent == sentTender && (state == saleInvoiced || state == saleInvoicedOpen):
		act("if that is wrong, ", "correct the payment on its invoice", true, "invoice", "")
	case sent == sentTender || sent == sentAmount:
		act("if that is wrong, ", steps, managers, page, again)
		say(correctsOnly)
	default: // more, fewer or mixed, and paid
		if sent != sentFewer {
			say("Ring up what is missing from " + code + " as a new sale.")
		}
		if sent != sentMore {
			items := "refund what they are not taking on its receipt" + putBack(o)
			if v.RefundForm {
				items = "refund what they are not taking below" + putBack(o)
			}
			if state == saleInvoicedOpen {
				items = "mark the order fulfilled and " + items
			}
			act("if the customer is not taking all of "+code+", ", items, true, page, "")
			if putBack(o) != restock {
				say("Leave the box off for food that was cooked.")
			}
		}
		say("Check the amount you took against what is recorded.")
	}
	if paid && (sent == sentTender || sent == sentAmount) {
		say("If the customer paid twice, give the second payment back.")
	}
	return w
}
