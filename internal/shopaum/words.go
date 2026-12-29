// Package shopaum is what Aum understands in a customer's store (#1746):
// it reads a plain request ("order 2 coke classic 20oz"), finds the product
// in that store's own published catalog and decides what to do with the
// cart. It is rules only: no AI model, no network, no database. It never
// states a price or whether something can be ordered; the caller reads those
// from the store, and the cart's own checks have the last word.
package shopaum

import (
	"strconv"
	"strings"
	"unicode"
)

// units maps how people and labels write a unit to one spelling.
var units = map[string]string{
	"oz": "oz", "ozs": "oz", "ounce": "oz", "ounces": "oz",
	"l": "l", "lt": "l", "ltr": "l", "liter": "l", "liters": "l", "litre": "l", "litres": "l",
	"ml": "ml", "g": "g", "gram": "g", "grams": "g", "kg": "kg",
	"gal": "gal", "gallon": "gal", "gallons": "gal",
	"lb": "lb", "lbs": "lb", "pound": "lb", "pounds": "lb",
	"pt": "pt", "pint": "pt", "pints": "pt", "qt": "qt", "quart": "qt", "quarts": "qt",
	"pk": "pack", "pck": "pack", "pack": "pack", "packs": "pack", "ct": "pack", "count": "pack",
}

// same maps abbreviations and other spellings, a phrase at a time, to the
// one used for comparing. It applies to the request and to the catalog.
var same = []struct{ from, to []string }{
	{[]string{"coca", "cola"}, []string{"coke"}},
	{[]string{"cocacola"}, []string{"coke"}},
	{[]string{"mtn", "dew"}, []string{"mountain", "dew"}},
	{[]string{"mt", "dew"}, []string{"mountain", "dew"}},
	{[]string{"doctor"}, []string{"dr"}},
	{[]string{"7", "up"}, []string{"7up"}},
	{[]string{"seven", "up"}, []string{"7up"}},
	{[]string{"m", "and", "ms"}, []string{"mms"}},
	{[]string{"m", "ms"}, []string{"mms"}},
	{[]string{"m", "and", "m"}, []string{"mms"}},
	{[]string{"oj"}, []string{"orange", "juice"}},
	{[]string{"choc"}, []string{"chocolate"}},
	{[]string{"orig"}, []string{"original"}},
	{[]string{"reg"}, []string{"regular"}},
	{[]string{"straw"}, []string{"strawberry"}},
	{[]string{"chkn"}, []string{"chicken"}},
	{[]string{"sm"}, []string{"small"}},
	{[]string{"med"}, []string{"medium"}},
	{[]string{"lg"}, []string{"large"}},
	{[]string{"lrg"}, []string{"large"}},
}

// filler says nothing about which product is meant.
var filler = set("a an the of some any and with for my me to in on please your this that " +
	"bottle bottles btl can cans bag bags bar bars each ea size flavor flavored flavour fl fluid item items")

// soft names the plain version of a product. Its absence on one side does
// not make two products different, but it breaks a tie.
var soft = set("classic original regular")

func set(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

var plain = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ä", "a", "ã", "a", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u",
	"ñ", "n", "ç", "c", "'", "", "’", "", "‘", "", "½", " 0.5 ", "®", "", "™", "")

// split breaks text into lowercase words and numbers. "20oz" is 20 and oz;
// a point between digits stays in the number.
func split(s string) []string {
	rs := []rune(plain.Replace(strings.ToLower(s)))
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
		}
	}
	for i, r := range rs {
		switch {
		case unicode.IsDigit(r):
			if len(cur) > 0 && !unicode.IsDigit(cur[len(cur)-1]) && cur[len(cur)-1] != '.' {
				flush()
			}
			cur = append(cur, r)
		case r == '.' && len(cur) > 0 && unicode.IsDigit(cur[len(cur)-1]) && i+1 < len(rs) && unicode.IsDigit(rs[i+1]):
			cur = append(cur, r)
		case r == '/' && len(cur) == 1 && cur[0] == '1' && i+1 < len(rs) && (rs[i+1] == '2' || rs[i+1] == '4'):
			cur = append(cur, r)
		case r == '&':
			flush()
			out = append(out, "and")
		case unicode.IsLetter(r) || unicode.IsMark(r):
			if len(cur) > 0 && (unicode.IsDigit(cur[len(cur)-1])) {
				flush()
			}
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	for i, w := range out {
		switch strings.ReplaceAll(w, "/", "") {
		case "12":
			if w == "1/2" {
				out[i] = "0.5"
			}
		case "14":
			if w == "1/4" {
				out[i] = "0.25"
			}
		}
		// "1.0" and "1" are one number.
		if isNumber(out[i]) && strings.Contains(out[i], ".") {
			out[i] = strings.TrimSuffix(strings.TrimRight(out[i], "0"), ".")
		}
	}
	return out
}

func isNumber(w string) bool {
	if w == "" {
		return false
	}
	_, err := strconv.ParseFloat(w, 64)
	return err == nil && w[0] >= '0' && w[0] <= '9'
}

// isMeasure reports a size such as "20oz" or "12pack".
func isMeasure(w string) bool {
	n, u := cutMeasure(w)
	return n != "" && u != ""
}

func cutMeasure(w string) (number, unit string) {
	i := 0
	for i < len(w) && (w[i] >= '0' && w[i] <= '9' || w[i] == '.') {
		i++
	}
	if i == 0 {
		return "", ""
	}
	u := w[i:]
	if u != "" && units[u] != u {
		return "", ""
	}
	return w[:i], u
}

// words is text ready to compare: one spelling per word, a number joined to
// its unit ("20 fl oz" is "20oz"), plurals without their s, filler left out.
func words(s string) []string { return tidy(split(s)) }

func tidy(in []string) []string {
	ws := in
	for _, a := range same {
		ws = replace(ws, a.from, a.to)
	}
	var out []string
	for i := 0; i < len(ws); i++ {
		w := ws[i]
		if isNumber(w) || w == "half" {
			j := i + 1
			for j < len(ws) && (ws[j] == "fl" || ws[j] == "fluid" || (w == "half" && ws[j] == "a")) {
				j++
			}
			if j < len(ws) && units[ws[j]] != "" {
				if w == "half" {
					w = "0.5"
				}
				out = append(out, w+units[ws[j]])
				i = j
				continue
			}
			out = append(out, w)
			continue
		}
		switch units[w] {
		case "gal", "pt", "qt":
			out = append(out, "1"+units[w]) // "a gallon of milk"
			continue
		case "pack":
			continue // "a pack of gum"
		}
		if filler[w] {
			continue
		}
		out = append(out, singular(w))
	}
	return out
}

func singular(w string) string {
	if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") {
		return w[:len(w)-1]
	}
	return w
}

func replace(ws, from, to []string) []string {
	var out []string
	for i := 0; i < len(ws); i++ {
		if i+len(from) <= len(ws) {
			hit := true
			for j := range from {
				if ws[i+j] != from[j] {
					hit = false
					break
				}
			}
			if hit {
				out = append(out, to...)
				i += len(from) - 1
				continue
			}
		}
		out = append(out, ws[i])
	}
	return out
}

// near reports whether b is a likely misspelling of a: the same first
// letter, and one slip in five to seven letters or two in eight or more.
// Shorter words are too easily another word ("cake" is not "coke").
func near(a, b string) bool {
	x, y := []rune(a), []rune(b)
	n := min(len(x), len(y))
	if n < 5 || x[0] != y[0] || isNumber(a[:1]) {
		return false
	}
	limit := 1
	if n >= 8 {
		limit = 2
	}
	if d := len(x) - len(y); d > limit || -d > limit {
		return false
	}
	return slips(x, y) <= limit
}

// slips is the edit distance, counting two swapped neighbours as one.
func slips(a, b []rune) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}
