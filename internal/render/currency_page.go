package render

import (
	"fmt"
	"html/template"

	"aumkeeper/internal/currency"
)

// markCurrency tells a page's scripts which currency the business uses
// (#1334), as attributes on the <html> element, which every script can read
// as soon as it runs:
//
//	<html lang="en" data-currency="NPR" data-currency-symbol="Rs " data-currency-lakh>
//
// A page in US dollars, or with no business, is returned unchanged; scripts
// that find no data-currency keep writing dollars as before.
func markCurrency(page []byte, code string) []byte {
	if code == "" || code == currency.DefaultCode {
		return page
	}
	i := indexFold(page, "<html")
	if i < 0 {
		return page
	}
	end := i + len("<html")
	if end < len(page) && isWord(page[end]) {
		return page // some other tag, such as <htmlfoo>
	}
	c := currency.For(code)
	attrs := fmt.Sprintf(` data-currency="%s" data-currency-symbol="%s" data-currency-decimals="%d"`,
		template.HTMLEscapeString(c.Code), template.HTMLEscapeString(c.Symbol), c.Decimals)
	if c.Lakh {
		attrs += " data-currency-lakh"
	}
	out := make([]byte, 0, len(page)+len(attrs))
	out = append(out, page[:end]...)
	out = append(out, attrs...)
	return append(out, page[end:]...)
}
