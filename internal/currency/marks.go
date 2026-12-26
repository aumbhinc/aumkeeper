package currency

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Other is reported for a currency AumKeeper cannot name.
const Other = "OTHER"

// Currencies AumKeeper does not offer but must recognize, so an amount in
// one is never read as the business's own. A code that is also an everyday
// word or abbreviation (CUP, TRY, TOP, ALL) is left out on purpose.
var knownCodes = []string{
	"AED", "AUD", "BDT", "BRL", "CAD", "CHF", "CNY", "EUR", "GBP", "HKD", "IDR", "INR", "JPY", "KRW", "KWD",
	"LKR", "MXN", "MYR", "NZD", "PKR", "QAR", "SAR", "SGD", "THB", "TWD", "ZAR",
}

// knownMarks are signs and names of those currencies.
var knownMarks = map[string]string{"€": "EUR", "euro": "EUR", "euros": "EUR", "£": "GBP", "₹": "INR", "₩": "KRW", "฿": "THB"}

// dollarPrefixes say whose "$" it is when written against the sign: "C$20".
var dollarPrefixes = map[string]string{
	"US": "USD", "C": "CAD", "CA": "CAD", "CAN": "CAD", "CDN": "CAD", "A": "AUD", "AU": "AUD", "AUS": "AUD",
	"NZ": "NZD", "HK": "HKD", "S": "SGD", "SG": "SGD", "NT": "TWD", "R": "BRL", "MX": "MXN",
}

// Known reports whether code is a currency code this package recognizes,
// registered or not.
func Known(code string) bool {
	_, ok := currencies[code]
	return ok || slices.Contains(knownCodes, code)
}

// OtherSigns are the signs that other registered currencies use and c does
// not, so in a business that uses c they never mean c.
func (c Currency) OtherSigns() []string {
	var out []string
	for _, o := range All() {
		for _, s := range o.Signs {
			if o.Code != c.Code && !c.uses(s) && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// uses reports whether mark is c's own code, one of its signs or its unit's
// name: for USD "usd", "$", "dollar" or "dollars".
func (c Currency) uses(mark string) bool {
	if strings.EqualFold(mark, c.Code) || (c.Symbol != "" && strings.EqualFold(mark, strings.TrimSpace(c.Symbol))) {
		return true
	}
	if words := strings.Fields(c.Name); len(words) > 1 {
		if unit := words[len(words)-1]; strings.EqualFold(mark, unit) || strings.EqualFold(mark, unit+"s") {
			return true
		}
	}
	return slices.ContainsFunc(c.Signs, func(s string) bool { return strings.EqualFold(mark, s) })
}

// markToken finds what could be a mark: a dollar sign with its country's
// letters, any other currency sign, or a whole word.
var markToken = func() *regexp.Regexp {
	var p []string
	for k := range dollarPrefixes {
		p = append(p, k)
	}
	// Longest first, though the "$" that must follow settles it anyway.
	slices.SortFunc(p, func(a, b string) int { return len(b) - len(a) })
	return regexp.MustCompile(`(?i:` + strings.Join(p, "|") + `)\$|\p{Sc}|[\p{L}\p{M}]+`)
}()

// markCode is the currency one mark names in a business that uses c: c's
// own code when c uses that mark, another code, Other, or "" for a word
// that names none.
func (c Currency) markCode(mark string) string {
	if c.uses(mark) {
		return c.Code
	}
	if prefix, ok := strings.CutSuffix(mark, "$"); ok && prefix != "" {
		return dollarPrefixes[strings.ToUpper(prefix)]
	}
	code := ""
	for _, o := range All() {
		if !o.uses(mark) {
			continue
		}
		if code != "" {
			return Other // shared by several; which one is not ours to guess
		}
		code = o.Code
	}
	if code != "" {
		return code
	}
	if code, ok := knownMarks[strings.ToLower(mark)]; ok {
		return code
	}
	if up := strings.ToUpper(mark); slices.Contains(knownCodes, up) {
		return up
	}
	if r := []rune(mark); len(r) == 1 && unicode.Is(unicode.Sc, r[0]) {
		return Other
	}
	return ""
}

// Marked is the currency shown on one amount, such as "$6.50", "Rs. 50" or
// "C$20", in a business that uses c. A mark of another currency wins over
// c's own ("$20 CAD"). It is "" when no mark is recognized.
func (c Currency) Marked(amount string) string {
	shown := ""
	for _, m := range markToken.FindAllString(amount, -1) {
		switch code := c.markCode(m); code {
		case "":
		case c.Code:
			shown = code
		default:
			return code
		}
	}
	return shown
}

const markGap = `[ \t\x{00a0}]{0,3}`

var (
	// After a mark: an optional dot or colon, an optional second sign
	// ("CAD $20", "INR Rs 50") and the number.
	numberAfter = regexp.MustCompile(`^([.:]?)(` + markGap + `)(?:(?:\p{Sc}|(?i:rs)\.?)` + markGap + `)?(\.?\p{Nd}[\p{Nd}.,]*)`)
	// Before a mark: a number, as in "50 USD" and "50/- Rs".
	numberBefore = regexp.MustCompile(`(\p{Nd}[\p{Nd}.,]*)(?:/-)?` + markGap + `$`)
	// "RS50X", "USD50-B", "50 USD-1": the text goes on, so it is a code.
	goesOn    = regexp.MustCompile(`^-?[\p{L}\p{Nd}]|^-`)
	partOf    = regexp.MustCompile(`[\p{L}\p{Nd}][-_/]$`)
	codeWord  = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:sku|model|part)[ \t]*(?:no\.?|number)?[ \t]*[:#]?[ \t]*$`)
	twoPlaces = regexp.MustCompile(`^[\p{Nd},]*(?:\.\p{Nd}{2}|,\p{Nd}{2,3}(?:\.\p{Nd}{2})?)$`)
	// Words around a price, for "RS 50" that could also be a model name.
	priceBefore = regexp.MustCompile(`(?i)(?:(?:^|[^\p{L}])(?:for|at|is|cost|costs|price|priced|total|paid|pay|amount|rate|mrp)|[@:=|])[ \t]*$`)
	priceAfter  = regexp.MustCompile(`(?i)^[ \t]*(?:/|(?:each|ea|per|only|cash|total)(?:[^\p{L}]|$))`)
	serialPort  = regexp.MustCompile(`^(?:232|422|485)$`)
)

// NamesOther reports whether text is a name with another currency's sign,
// code or name in it, on a number or not: "€5 Gift Card", "Euro plug
// adapter", "AED trainer". A catalog name like that is skipped when the
// owner's words are checked, because "Sell 2 euro plug adapters" would
// otherwise read as 2 euros (#1342). A name that is nothing but marks
// ("Euro", "EUR") is not one, so it cannot hide a real "50 euro".
func (c Currency) NamesOther(text string) bool {
	other, rest := false, text
	for _, m := range markToken.FindAllString(text, -1) {
		if code := c.markCode(m); code != "" {
			other = other || code != c.Code
			rest = strings.Replace(rest, m, " ", 1)
		}
	}
	return other && strings.ContainsFunc(rest, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// ForeignIn returns the currency of the first amount in text that is marked
// as another currency than c, or "". Only a sign, code or name written next
// to a number counts, so product names, SKUs and phone numbers do not.
func (c Currency) ForeignIn(text string) string {
	for _, line := range strings.Split(text, "\n") {
		for _, at := range markToken.FindAllStringIndex(line, -1) {
			code := c.markCode(line[at[0]:at[1]])
			if code != "" && code != c.Code && onAmount(line, at[0], at[1]) {
				return code
			}
		}
	}
	return ""
}

// onAmount reports whether the mark at line[from:to] is written on a number.
func onAmount(line string, from, to int) bool {
	mark, before, after := line[from:to], line[:from], line[to:]
	next := numberAfter.FindStringSubmatchIndex(after)
	prev := numberBefore.FindStringSubmatchIndex(before)
	if strings.ContainsFunc(mark, func(r rune) bool { return unicode.Is(unicode.Sc, r) }) {
		return next != nil || prev != nil
	}
	// A word could be part of a name or a SKU.
	if partOf.MatchString(before) || codeWord.MatchString(before) {
		return false
	}
	rs := strings.EqualFold(mark, "rs")
	if next != nil {
		number, rest := strings.TrimRight(after[next[6]:next[7]], ".,"), after[next[7]:]
		attached := next[6] == 0
		if !attached || !goesOn.MatchString(rest) {
			dotted := next[2] != next[3]
			model := rs && !dotted && !twoPlaces.MatchString(number) && (mark == "RS" || serialPort.MatchString(number))
			if !model || priceBefore.MatchString(before) || priceAfter.MatchString(rest) {
				return true
			}
		}
		return false // it belongs to that number, not to one before it
	}
	if prev != nil && !goesOn.MatchString(after) {
		return mark != "RS" || twoPlaces.MatchString(before[prev[2]:prev[3]]) ||
			priceBefore.MatchString(before[:prev[0]]) || priceAfter.MatchString(after)
	}
	return false
}
