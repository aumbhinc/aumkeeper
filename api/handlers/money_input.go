package handlers

import "net/http"

// typedMoney prepares an amount the owner typed for the form's own reader
// (#1337). In a US dollar business it changes nothing. Otherwise the text is
// read in the business's currency, and an error is a message for the owner:
// "$50" is refused in a rupee business, never saved as 50 rupees.
func typedMoney(r *http.Request, s string) (string, error) {
	return businessCurrency(r).PlainTyped(s)
}
