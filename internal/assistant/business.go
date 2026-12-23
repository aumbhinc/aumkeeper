package assistant

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"aumkeeper/internal/currency"
)

// Business is the country and currency Aum answers in (#1342): ISO codes
// from the workspace, never from a request body or a model answer. The zero
// value is a business from before currencies: the United States, dollars.
type Business struct {
	Country  string
	Currency string
}

func (b Business) money() currency.Currency { return currency.For(b.Currency) }

// amounts names the currency inside a prompt.
func (b Business) amounts() string {
	c := b.money()
	if c.Code == currency.DefaultCode {
		return "dollars"
	}
	return currencyName(c.Code)
}

// currencyName is "NPR (Nepalese rupee)", or the bare code when that is all
// this version knows.
func currencyName(code string) string {
	if c, ok := currency.Lookup(code); ok {
		return fmt.Sprintf("%s (%s)", c.Code, c.Name)
	}
	return code
}

// Prompt is what every model request about a business says about its money.
func (b Business) Prompt() string {
	c := b.money()
	code := b.Country
	if code == "" {
		code = currency.DefaultCountry
	}
	country := code
	if known, ok := currency.LookupCountry(code); ok {
		country = known.Name
	}
	s := fmt.Sprintf("The business is in %s. Its currency is %s, written like %s, and its amounts are all in it. Never convert an amount or use an exchange rate.",
		country, currencyName(c.Code), c.Format(1234567.5))
	if code != currency.DefaultCountry {
		s += " Base advice on the business's own figures. Do not use prices, taxes, laws, examples or benchmarks from another country."
	}
	return s
}

// otherCurrency is what the model reports for a currency not registered.
const otherCurrency = "OTHER"

// currencyRule tells the model how to report the currency a text or picture
// shows. foreignCurrency acts on the answer.
const currencyRule = `the code of the currency the amounts are shown in, by a symbol, code or name; "" when none is shown; OTHER when it is one not listed or you cannot tell which. A sign several currencies share ("$", "Rs", "rupees") means the business's currency unless something else, such as another code or symbol or a supplier's address in another country, shows it is not. Never convert.`

// currencyCodes are the answers allowed in a reported currency.
func currencyCodes(b Business) []string {
	codes := []string{""}
	for _, c := range currency.All() {
		codes = append(codes, c.Code)
	}
	if own := b.money().Code; !slices.Contains(codes, own) {
		codes = append(codes, own)
	}
	return append(codes, otherCurrency)
}

// foreignCurrency returns the currency that reported, or a mark left on one
// of the amounts, shows to be other than the business's, or "" when there
// is none. An unmarked document counts as the business's currency.
func (b Business) foreignCurrency(reported string, amounts ...string) string {
	own := b.money().Code
	if r := strings.ToUpper(strings.TrimSpace(reported)); r != "" && r != own && markedCurrency(r) != own {
		return r
	}
	for _, a := range amounts {
		if m := markedCurrency(a); m != "" && m != own {
			return m
		}
	}
	return ""
}

// markedCurrency is the currency whose symbol or code is written on an
// amount such as "$6.50" or "Rs. 50", or "" when there is none we know.
func markedCurrency(amount string) string {
	var letters strings.Builder
	sign := ""
	for _, r := range amount {
		switch {
		case r == '₨':
			letters.WriteString("Rs")
		case unicode.Is(unicode.Sc, r):
			sign = string(r)
		case unicode.IsLetter(r):
			letters.WriteRune(r)
		}
	}
	for _, c := range currency.All() {
		symbol := strings.TrimSpace(c.Symbol)
		if sign == symbol || strings.EqualFold(letters.String(), symbol) || strings.EqualFold(letters.String(), c.Code) {
			return c.Code
		}
	}
	if sign != "" {
		return otherCurrency
	}
	return ""
}

// foreignQuestion is what the owner is asked instead of saving an amount in
// another currency. what is "This invoice" or similar.
func (b Business) foreignQuestion(what, shown string) string {
	name := "another currency"
	if _, ok := currency.Lookup(shown); ok {
		name = currencyName(shown)
	}
	own := b.money().Code
	return fmt.Sprintf("%s is in %s, but your business works in %s. Nothing was saved, and Aum does not convert money. What are the amounts in %s?",
		what, name, currencyName(own), own)
}

// CurrencyQuestion is returned instead of a draft when a document is in
// another currency. Message is the question for the owner.
type CurrencyQuestion struct{ Message string }

func (e *CurrencyQuestion) Error() string { return e.Message }
