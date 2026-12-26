package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Manual subscription payments on /admin/billing (#938):
//
//	POST /admin/billing/orders/{id}/payments   record a payment or refund

// paymentMethodLabels names PlanPaymentMethods for staff.
var paymentMethodLabels = map[string]string{
	"cash": "Cash", "check": "Check", "card": "Card terminal", "bank_transfer": "Bank transfer", "other": "Other",
}

// fullRefundHint tells staff what refunding all of paid does to an active
// order's plan, before they record it.
func fullRefundHint(outcome, paid string) string {
	switch outcome {
	case domain.FullRefundRestores:
		return "Refunding all " + paid + " puts back the plan, locations, price and dates from before this order."
	case domain.FullRefundEnds:
		return "Refunding all " + paid + " ends the plan: this business had none before this order."
	case domain.FullRefundUntracked:
		return "A full refund can't be recorded: this order was activated before AumKeeper kept what an order replaces."
	case domain.FullRefundChanged:
		return "A full refund can't be recorded: the plan has changed since this order, for example by a later payment."
	case domain.FullRefundCard:
		return "A full refund can't be recorded: this order replaced a card plan. Check it in Stripe first."
	}
	return ""
}

// newFormKey is a random idempotency key for one rendered form, so
// submitting it twice records one entry.
func newFormKey() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// centsInput formats cents for an amount field: 3450 is "34.50".
func centsInput(c int) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }

// addPayments fills each order row's balance, history and form keys. It
// reports false, leaving the rows alone, when the ledger can't be read: the
// page must not offer money actions against balances it doesn't know.
func addPayments(ctx context.Context, svc *services.BillingService, orders []domain.PlanOrder, rows []render.BillingOrder) bool {
	ids := make([]int, len(orders))
	for i, o := range orders {
		ids[i] = o.ID
	}
	pays, err := svc.OrderPayments(ctx, ids)
	if err != nil {
		log.Println("❌ plan payments:", err)
		return false
	}
	for i, o := range orders {
		row := &rows[i]
		// Plan money is AumKeeper's: US dollars, labeled as planOrderRow
		// labels the order's total (#1343).
		pm := currency.PlatformFor(o.WorkspaceCurrency)
		money := func(cents int) string { return pm.Amount(int64(cents)) }
		row.PeriodsDue = o.PeriodsDue
		row.Key, row.RefundKey = newFormKey(), newFormKey()
		for _, p := range pays[o.ID] {
			if p.Kind == domain.PlanPaymentRefund {
				row.PaidCents -= p.AmountCents
			} else {
				row.PaidCents += p.AmountCents
			}
			method := paymentMethodLabels[p.Method]
			if method == "" {
				method = p.Method
			}
			row.Payments = append(row.Payments, render.BillingPayment{
				When: p.RecordedAt.Format("Jan 2, 2006"), Refund: p.Kind == domain.PlanPaymentRefund,
				Amount: money(p.AmountCents), Method: method, Reference: p.Reference, By: p.RecordedBy,
			})
		}
		row.Paid = money(row.PaidCents)
		if o.Status == domain.OrderActivated {
			row.RefundHint = fullRefundHint(o.FullRefund, row.Paid)
		}
		if row.DueCents = domain.PlanOrderDueCents(o); row.DueCents > 0 {
			bal := max(0, row.DueCents-row.PaidCents)
			row.Due, row.Balance, row.BalanceInput = money(row.DueCents), money(bal), centsInput(bal)
		} else {
			// One period, until the first payment says how many.
			row.BalanceInput = centsInput(o.Rate.TotalCents(o.Locations))
		}
	}
	return true
}

// paymentNotice is the message after a recorded entry.
func paymentNotice(q url.Values) string {
	switch q.Get("paid") {
	case "partial":
		return "Payment recorded. Balance still due: " + q.Get("bal") + ". The plan starts once it is paid."
	case "activated":
		return "Paid in full. The plan is active through " + q.Get("through") + "."
	case "refund":
		return "Partial refund recorded. Plan dates are unchanged."
	case "reversed":
		return "Refunded in full. The plan, locations, price and dates from before this order are back."
	case "ended":
		return "Refunded in full. No paid days remain, so the plan has ended."
	case "duplicate":
		return "That form was already submitted. Nothing new was recorded."
	}
	return ""
}

func (h *AdminBillingHandler) recordPayment(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	raw := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/admin/billing/orders/"), "/payments")
	id, err := strconv.Atoi(raw)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	cents, ok := parseDollars(r.PostFormValue("amount"))
	if !ok || cents <= 0 {
		http.Redirect(w, r, "/admin/billing?err="+string(services.PayErrAmount), http.StatusSeeOther)
		return
	}
	periods, _ := strconv.Atoi(r.PostFormValue("periods"))
	res, err := h.Service.RecordPlanPayment(r.Context(), acct.User, domain.PlanPaymentInput{
		OrderID: id, Kind: domain.PlanPaymentKind(r.PostFormValue("kind")), AmountCents: int(cents),
		Periods: periods, Method: r.PostFormValue("method"), Reference: r.PostFormValue("reference"),
		Key: r.PostFormValue("key"),
	})
	var pe services.PaymentError
	switch {
	case errors.As(err, &pe):
		http.Redirect(w, r, "/admin/billing?err="+url.QueryEscape(string(pe)), http.StatusSeeOther)
		return
	case errors.Is(err, services.ErrOrderNotFound):
		http.Redirect(w, r, "/admin/billing?err=noorder", http.StatusSeeOther)
		return
	case err != nil:
		log.Println("❌ record plan payment:", err)
		http.Error(w, "Something went wrong. Nothing was recorded. Please try again.", http.StatusInternalServerError)
		return
	}
	q := url.Values{}
	switch {
	case res.Duplicate:
		q.Set("paid", "duplicate")
	case res.Ended:
		q.Set("paid", "ended")
	case res.Reversed:
		q.Set("paid", "reversed")
	case res.Payment.Kind == domain.PlanPaymentRefund:
		q.Set("paid", "refund")
	case res.Activated && res.PaidThrough != nil:
		q.Set("paid", "activated")
		q.Set("through", res.PaidThrough.Format("Jan 2, 2006"))
	default:
		q.Set("paid", "partial")
		q.Set("bal", currency.PlatformFor("").Amount(int64(res.BalanceCents())))
	}
	http.Redirect(w, r, "/admin/billing?"+q.Encode(), http.StatusSeeOther)
}
