package handlers

import (
	"net/http"

	"aumkeeper/internal/currency"
)

// signedAmount writes cents with the typographic minus sign the purchasing
// pages use.
func signedAmount(cur currency.Currency, cents int64) string {
	if cents < 0 {
		return "−" + cur.Cents(-cents)
	}
	return cur.Cents(cents)
}
