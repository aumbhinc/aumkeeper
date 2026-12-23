package handlers

import (
	"net/http"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// accountCurrency is how the signed-in business's amounts are written.
// Signed-out pages use the store's currency instead.
func accountCurrency(acct domain.Account) currency.Currency {
	if acct.Workspace == nil {
		return currency.For("")
	}
	return currency.For(acct.Workspace.Currency)
}

// requestCurrency is accountCurrency for the request's account.
func requestCurrency(r *http.Request) currency.Currency {
	acct, _ := AccountFrom(r.Context())
	return accountCurrency(acct)
}

// signedAmount writes cents with the typographic minus sign the purchasing
// pages use.
func signedAmount(cur currency.Currency, cents int64) string {
	if cents < 0 {
		return "−" + cur.Cents(-cents)
	}
	return cur.Cents(cents)
}
