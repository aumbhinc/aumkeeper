package currency

import (
	"fmt"
	"strings"
	"unicode"
)

// typedMarks are the ways people write each currency next to an amount, in
// any letter case. Every currency in the registry needs an entry.
var typedMarks = map[string][]string{
	"USD": {"$", "US$", "USD"},
	// "रू" is a common spelling of "रु", and "₨" the older rupee sign. "₹"
	// is left out: it is the Indian rupee's.
	"NPR": {"Rs", "Rs.", "NRs", "NRs.", "रु", "रु.", "रू", "रू.", "₨", "NPR"},
}

// localZero is the zero of the second set of digits a currency's owners
// type: ०१२३४५६७८९. The other nine follow it in Unicode.
var localZero = map[string]rune{"NPR": '०'}

// maxWholeDigits keeps every amount far inside an int64. Each form still has
// its own, lower, limit.
const maxWholeDigits = 12

// InputError says why a typed amount was refused, in words for the owner.
type InputError struct {
	Currency Currency // the business's
	Other    string   // the other currency's mark that was typed, if any
	TooLarge bool
}

func (e *InputError) Error() string {
	mark := strings.TrimSpace(e.Currency.Symbol)
	switch {
	case e.Other != "":
		return fmt.Sprintf("Amounts here are in %s, not %s. Enter the amount in %s, such as %s.", mark, e.Other, mark, e.Currency.Cents(12345650))
	case e.TooLarge:
		return "That amount is too large. Check the number."
	}
	return fmt.Sprintf("Enter an amount in %s, such as %s.", mark, e.Currency.Cents(12345650))
}

// Parse reads an amount as an owner types it, in hundredths: "1234.5",
// "Rs 1,23,456.50", "रु १,२३,४५६". The currency's own mark may stand before
// or after the number. Another currency's mark is refused, never dropped: 50
// dollars must not become 50 rupees. Commas must group the digits in
// thousands or, where the currency does, in lakhs. Anything unclear is
// refused, and every error is an *InputError. No float is used.
func (c Currency) Parse(s string) (int64, error) {
	refuse := func(e InputError) (int64, error) {
		e.Currency = c
		return 0, &e
	}
	rest, neg := cutMinus(strings.TrimSpace(s))
	if n := markBefore(rest, typedMarks[c.Code]); n > 0 {
		rest = strings.TrimSpace(rest[n:])
		if !neg {
			rest, neg = cutMinus(rest)
		}
	} else if n := markAfter(rest, typedMarks[c.Code]); n > 0 {
		rest = strings.TrimSpace(rest[:len(rest)-n])
	}
	if other := otherMark(rest); other != "" {
		return refuse(InputError{Other: other})
	}
	rest, ok := c.asciiDigits(rest)
	if !ok {
		return refuse(InputError{})
	}
	whole, frac, hasFrac := strings.Cut(rest, ".")
	whole, ok = c.ungroup(whole)
	// ".50" is refused because "Rs .50" can be a slip for "Rs. 50".
	if !ok || hasFrac && (frac == "" || len(frac) > min(c.Decimals, 2) || !digitsOnly(frac)) {
		return refuse(InputError{})
	}
	if len(whole) > maxWholeDigits {
		return refuse(InputError{TooLarge: true})
	}
	var n int64
	for _, d := range whole + frac + strings.Repeat("0", 2-len(frac)) {
		n = n*10 + int64(d-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

// PlainTyped prepares an amount typed for a form that has its own reader. Those readers
// were written for US dollars and disagree about odd input, so in a US
// dollar business the text comes back untouched and each form behaves as it
// always has. In any other currency Parse decides, and the reader gets a
// plain "123456.50". Blank stays blank: the form says whether that is allowed.
func (c Currency) PlainTyped(s string) (string, error) {
	if c.UsesUSReaders() || strings.TrimSpace(s) == "" {
		return s, nil
	}
	n, err := c.Parse(s)
	if err != nil {
		return "", err
	}
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	return fmt.Sprintf("%s%d.%02d", sign, n/100, n%100), nil
}

// UsesUSReaders reports whether the business's forms read amounts the way
// they did before other currencies existed. See PlainTyped.
func (c Currency) UsesUSReaders() bool { return c.Code == DefaultCode || c.Code == "" }

func cutMinus(s string) (string, bool) {
	rest, ok := strings.CutPrefix(s, "-")
	return strings.TrimSpace(rest), ok
}

// markBefore returns the length of the longest mark s starts with, or 0.
func markBefore(s string, marks []string) int {
	n := 0
	for _, m := range marks {
		if len(m) > n && len(m) <= len(s) && strings.EqualFold(s[:len(m)], m) {
			n = len(m)
		}
	}
	return n
}

// markAfter returns the length of the longest mark s ends with, or 0.
func markAfter(s string, marks []string) int {
	n := 0
	for _, m := range marks {
		if len(m) > n && len(m) <= len(s) && strings.EqualFold(s[len(s)-len(m):], m) {
			n = len(m)
		}
	}
	return n
}

// otherMark finds a currency mark left in s once the business's own is gone:
// any currency sign, or another registered currency's letters.
func otherMark(s string) string {
	for _, r := range s {
		if unicode.Is(unicode.Sc, r) {
			return string(r)
		}
	}
	letters := strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsDigit(r) || strings.ContainsRune("-,", r) })
	for _, c := range All() {
		for _, m := range typedMarks[c.Code] {
			if one := []string{m}; markBefore(letters, one) > 0 || markAfter(letters, one) > 0 {
				return strings.TrimSuffix(m, ".")
			}
		}
	}
	return ""
}

// asciiDigits turns the currency's local digits into 0 to 9. A number that
// mixes the two sets is refused: १ is one, but is easily taken for a nine.
func (c Currency) asciiDigits(s string) (string, bool) {
	zero, has := localZero[c.Code]
	if !has {
		return s, true
	}
	var local, ascii bool
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= zero && r <= zero+9:
			local = true
			return '0' + r - zero
		case r >= '0' && r <= '9':
			ascii = true
		}
		return r
	}, s)
	return out, !(local && ascii)
}

// ungroup removes the commas from a whole number, if they are where the
// currency puts them.
func (c Currency) ungroup(s string) (string, bool) {
	parts := strings.Split(s, ",")
	first, last := parts[0], len(parts)-1
	thousands, lakh := len(first) <= 3, c.Lakh && len(first) <= 2
	for i, p := range parts {
		if !digitsOnly(p) {
			return "", false
		}
		if i > 0 {
			thousands = thousands && len(p) == 3
			if i == last {
				lakh = lakh && len(p) == 3
			} else {
				lakh = lakh && len(p) == 2
			}
		}
	}
	return strings.Join(parts, ""), last == 0 || thousands || lakh
}

// digitsOnly reports whether s is one or more of 0 to 9.
func digitsOnly(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
