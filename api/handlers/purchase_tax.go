package handlers

import (
	"fmt"
	"net/http"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Tax on purchases (#1538): what the purchasing and product pages say about
// it. A business that hasn't chosen a treatment is told and asked nothing.

// costTaxHint says how to type a cost, so that the stock's value and the
// books hold the same amount.
func costTaxHint(ws domain.Workspace) string {
	inline := ws.Tax().Inline()
	switch ws.PurchaseTax {
	case domain.PurchaseTaxRecoverable:
		return fmt.Sprintf("Enter it without %s, which you claim back.", inline)
	case domain.PurchaseTaxInCost:
		return fmt.Sprintf("Enter it with %s included, as you can't claim it back.", inline)
	}
	return ""
}

// billTooHighHint adds the likely reason a bill is above the goods received.
func billTooHighHint(ws *domain.Workspace) string {
	inline := ws.Tax().Inline()
	switch ws.PurchaseTax {
	case domain.PurchaseTaxRecoverable:
		return fmt.Sprintf(" If the total includes %s, enter that too: only the rest is compared with what arrived.", inline)
	case domain.PurchaseTaxInCost:
		return fmt.Sprintf(" This also happens when the order's costs were entered without %s.", inline)
	}
	return ""
}

// billTax fills in the bill form's tax part and checks the order's costs
// against its bills. Nothing it shows is saved unless the owner types it.
func (h *PurchasingHandler) billTax(r *http.Request, d *render.PurchaseOrderDetail, rec repository.POReconciliation) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil {
		return
	}
	ws, tax := *acct.Workspace, businessTax(r)
	money, inline := currency.For(ws.Currency).Cents, tax.Inline()

	// A gap of exactly the tax is the mark of costs typed the other way.
	claimed := rec.BilledCents - rec.BilledCostCents
	switch {
	case claimed > 0 && rec.UnbilledCents == claimed:
		d.CostsLookWrong = fmt.Sprintf("What arrived is %s more than the bills without %s, which is exactly the %s on them. The costs on this order were probably entered with %s. Your stock then looks worth more, and your profit less, than in fact. Correct the cost on each product.",
			money(claimed), inline, inline, inline)
	case claimed == 0 && rec.BilledTaxCents > 0 && rec.UnbilledCents == -rec.BilledTaxCents:
		d.CostsLookWrong = fmt.Sprintf("The bills are %s more than what arrived, which is exactly the %s on them. The costs on this order were probably entered without %s. Your stock then looks worth less, and your profit more, than in fact. Correct the cost on each product.",
			money(rec.BilledTaxCents), inline, inline)
	}

	f := &render.BillTaxForm{Treatment: ws.PurchaseTax}
	rate := ws.SaleTax.Rate
	if rate <= 0 {
		rate = tax.SuggestedRate
	}
	hint := rate > 0 && rec.UnbilledCents > 0
	switch ws.PurchaseTax {
	case domain.PurchaseTaxRecoverable:
		f.Effect = "It is kept apart, to claim back, and is not part of what your stock cost."
		// What arrived has no tax in it, so it is not the bill's total.
		d.SuggestedBill = ""
		if hint {
			t := domain.SaleTax{Rate: rate}.On(rec.UnbilledCents)
			f.Hint = fmt.Sprintf("For comparison: %s arrived and isn't billed yet, and %s%% of that is %s, %s together.",
				money(rec.UnbilledCents), domain.FormatRate(rate), money(t), money(rec.UnbilledCents+t))
		}
	case domain.PurchaseTaxInCost:
		f.Effect = "It stays part of what your stock cost."
		if hint {
			t := domain.SaleTax{Rate: rate, Inclusive: true}.On(rec.UnbilledCents)
			f.Hint = fmt.Sprintf("For comparison: %s arrived and isn't billed yet, and at %s%% that holds %s of %s.",
				money(rec.UnbilledCents), domain.FormatRate(rate), money(t), inline)
		}
	default:
		return
	}
	if r.Method == http.MethodPost && r.PostFormValue("action") == "bill" {
		d.SuggestedBill, f.Tax, f.Invoice = r.PostFormValue("amount"), r.PostFormValue("tax"), r.PostFormValue("invoice")
	}
	d.BillTax = f
}
