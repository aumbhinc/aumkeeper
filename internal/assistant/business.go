package assistant

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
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
const otherCurrency = currency.Other

// currencyRule tells the model how to report the currency a text or picture
// shows. Which signs mean the business's currency depends on what that
// currency is: "$" does in a business that uses US dollars, and never in
// one that uses rupees. foreignCurrency acts on the answer.
func (b Business) currencyRule() string {
	c := b.money()
	s := `the code of the currency the amounts are shown in, by a symbol, code or name; "" when none is shown; OTHER when it is one not listed or you cannot tell which.`
	if len(c.Signs) > 0 {
		s += fmt.Sprintf(` %s means %s unless something else, such as another code or symbol or a supplier's address in another country, shows it is not.`, quoted(c.Signs), c.Code)
	}
	if others := c.OtherSigns(); len(others) > 0 {
		s += fmt.Sprintf(` %s never means %s: report the currency it shows, or OTHER when you cannot tell which.`, quoted(others), c.Code)
	}
	return s + " Never convert."
}

// quoted is `"Rs", "₨" or "rupees"`.
func quoted(signs []string) string {
	q := make([]string, len(signs))
	for i, s := range signs {
		q[i] = `"` + s + `"`
	}
	if len(q) == 1 {
		return q[0]
	}
	return strings.Join(q[:len(q)-1], ", ") + " or " + q[len(q)-1]
}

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
	c := b.money()
	if r := strings.ToUpper(strings.TrimSpace(reported)); r != "" {
		switch m := c.Marked(r); m {
		case c.Code:
		case "":
			return r
		default:
			return m
		}
	}
	for _, a := range amounts {
		if m := c.Marked(a); m != "" && m != c.Code {
			return m
		}
	}
	return ""
}

// photoLine is an invoice line as the photo review sends it back
// (assistant.js). The owner has confirmed its cost, so only that is checked
// and not a price printed in the item's name.
var photoLine = regexp.MustCompile(`(?m)^.*\| qty \p{Nd}+ \| (unit cost .+)$`)

// foreignText returns the currency other than the business's that the
// owner's own words or a pasted invoice show on an amount, or "" (#1342).
// It does not depend on what the model reported. The products are read only
// when something is found: a name or SKU in the catalog that holds another
// currency's sign, code or name is not an amount, so it is taken out first.
func (b Business) foreignText(cmd Command, products func() ([]domain.Product, error)) (string, error) {
	c := b.money()
	text := cmd.Text + "\n" + photoLine.ReplaceAllString(strings.ReplaceAll(cmd.InvoiceText, "\r", ""), "$1")
	shown := c.ForeignIn(text)
	if shown == "" {
		return "", nil
	}
	list, err := products()
	if err != nil {
		return "", err
	}
	for _, p := range list {
		for _, name := range []string{p.Name, p.SKU} {
			// Any name with another currency's mark in it, on a number or
			// not ("€5 Gift Card", "Euro plug adapter", SKU "INR 40"), so
			// the quantity before it is not read as an amount.
			if !c.NamesOther(name) {
				continue
			}
			words := strings.Fields(name)
			for i, w := range words {
				words[i] = regexp.QuoteMeta(w)
			}
			re, err := regexp.Compile(`(?i)(^|[^\p{L}\p{Nd}])` + strings.Join(words, `\s+`) + `s?($|[^\p{L}\p{Nd}])`)
			if err != nil {
				continue // not valid UTF-8; the text is still checked
			}
			text = re.ReplaceAllString(text, "${1}item${2}")
		}
	}
	return c.ForeignIn(text), nil
}

// foreignQuestion is what the owner is asked instead of saving an amount in
// another currency. what is "This invoice" or similar.
func (b Business) foreignQuestion(what, shown string) string {
	own := b.money().Code
	return fmt.Sprintf("%s is in %s, but your business works in %s. Nothing was saved, and Aum does not convert money. What are the amounts in %s?",
		what, shownName(shown), currencyName(own), own)
}

// PriceTagQuestion is asked instead of filling in a price whose tag shows
// another currency.
func (b Business) PriceTagQuestion(shown string) string {
	own := b.money().Code
	return fmt.Sprintf("That price tag is in %s, but your business works in %s. The price is left blank, and Aum does not convert money. What is the price in %s?",
		shownName(shown), currencyName(own), own)
}

// shownName names a currency a document shows, when it is one we know.
func shownName(shown string) string {
	if !currency.Known(shown) {
		return "another currency"
	}
	return currencyName(shown)
}

// CurrencyQuestion is returned instead of a draft when a document is in
// another currency. Message is the question for the owner.
type CurrencyQuestion struct{ Message string }

func (e *CurrencyQuestion) Error() string { return e.Message }
