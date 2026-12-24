package handlers

import (
	"net/http"

	"aumkeeper/internal/currency"
)

// businessCurrency is how the signed-in business's amounts are written
// (#1334): its own currency, or US dollars outside a business. AumKeeper's
// own plan prices are not business amounts and stay in dollars (#1343).
func businessCurrency(r *http.Request) currency.Currency {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return currency.For(acct.Workspace.Currency)
	}
	return currency.For("")
}

// signedAmount writes cents with the typographic minus sign the purchasing
// pages use.
func signedAmount(cur currency.Currency, cents int64) string {
	if cents < 0 {
		return "−" + cur.Cents(-cents)
	}
	return cur.Cents(cents)
}
