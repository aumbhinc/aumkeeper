package posreport

import (
	"math/bits"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxAmount is the largest amount (in cents) or quantity (in thousandths)
// that is believed. Ten thousand of them still add up inside an int64.
const maxAmount = 10_000_000_000_000

var pow10 = [...]uint64{1, 10, 100, 1000, 10_000, 100_000, 1_000_000, 10_000_000, 100_000_000, 1_000_000_000}

// number is mant / 10^scale, exactly as written in the file, so that no
// amount ever passes through a float.
type number struct {
	mant  int64
	scale int
}

type reading int

const (
	blank  reading = iota // nothing there, or a dash
	good                  // a number
	broken                // text that isn't a number
)

// currencyWords are the letters that may stand beside an amount. A closed
// list, so that "SKU123" is not an amount.
var currencyWords = set(`usd cad aud nzd eur gbp npr inr jpy cny krw mxn brl chf sek nok dkk pln czk huf ron
	zar aed sar qar kwd bhd omr jod sgd hkd twd thb php idr myr vnd pkr bdt lkr try ils egp ngn ghs kes cop clp pen
	us ca au nz hk c a s r rs re kr zl ft lei rp rm tk sr`)

// nepali writes the rupee sign as a currency word: its vowel is no letter.
var nepali = strings.NewReplacer("रू", "Rs", "रु", "Rs")

// unitWords are the letters that may stand after a quantity.
var unitWords = set(`ea each pc pcs lb lbs oz kg g gal gals l ltr ct cs unit units un pk`)

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

// core strips what surrounds the digits of an amount or quantity: currency,
// sign, brackets and CR. ok is false when something else stands there.
func core(s string, quantity bool) (digits string, neg, dash, ok bool) {
	open, shut, symbol := false, false, false
	word := func(w string) bool {
		w = strings.ToLower(w)
		switch {
		case quantity:
			return unitWords[w]
		case w == "cr":
			neg = true
			return true
		case w == "dr":
			return true
		case len(w) == 1:
			// C$ and the like; a lone letter could be anything.
			return currencyWords[w] && (symbol || strings.ContainsFunc(s, isSymbol))
		}
		return currencyWords[w]
	}
	for s != "" {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r >= '0' && r <= '9', (r == '.' || r == ',') && len(s) > 1 && s[1] >= '0' && s[1] <= '9':
			goto tail
		case unicode.IsSpace(r), r == '+', r == '\'', r == '.' && len(s) > 1:
		case isMinus(r):
			neg, dash = true, true
		case r == '(' && !open:
			open = true
		case isSymbol(r) && !quantity:
			symbol = true
		case unicode.IsLetter(r):
			end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
			if end < 0 || quantity || !word(s[:end]) {
				return "", false, false, false
			}
			if n = end; s[n] == '.' { // Rs.100
				n++
			}
		default:
			return "", false, false, false
		}
		s = s[n:]
	}
tail:
	for s != "" {
		r, n := utf8.DecodeLastRuneInString(s)
		if r >= '0' && r <= '9' || r == '.' && (len(s) < 2 || !letter(s[len(s)-2])) {
			break
		}
		switch {
		case unicode.IsSpace(r), r == '.':
		case isMinus(r):
			neg = true
		case r == ')' && open && !shut:
			shut, neg = true, true
		case isSymbol(r) && !quantity:
			symbol = true
		case unicode.IsLetter(r):
			start := strings.LastIndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
			if start < 0 {
				return "", false, false, false
			}
			_, w := utf8.DecodeRuneInString(s[start:])
			if start += w; !word(s[start:]) {
				return "", false, false, false
			}
			n = len(s) - start
		default:
			return "", false, false, false
		}
		s = s[:len(s)-n]
	}
	return s, neg, dash, open == shut
}

func isSymbol(r rune) bool { return unicode.Is(unicode.Sc, r) }
func isMinus(r rune) bool  { return r == '-' || r == '−' || r == '–' || r == '—' }

func isBlank(s string) bool {
	switch strings.ToLower(s) {
	case "", "-", "--", "---", "–", "—", "n/a", "na", "none", "null", "#n/a":
		return true
	}
	return false
}

// readNumber reads an amount or a quantity. comma says that the decimals
// come after a comma.
func readNumber(s string, comma, quantity bool) (number, reading) {
	if isBlank(s) {
		return number{}, blank
	}
	if len(s) > 48 {
		return number{}, broken
	}
	s, neg, dash, ok := core(nepali.Replace(s), quantity)
	if !ok {
		return number{}, broken
	}
	if s == "" {
		if dash { // "$ -" is how a spreadsheet shows zero
			return number{}, good
		}
		return number{}, broken
	}
	dec, group := byte('.'), byte(',')
	if comma {
		dec, group = group, dec
	}
	whole, frac := s, ""
	if i := strings.IndexByte(s, dec); i >= 0 {
		whole, frac = s[:i], s[i+1:]
	}
	var n number
	digits, run, groups := 0, 0, 0
	for i := 0; i < len(whole); {
		r, w := utf8.DecodeRuneInString(whole[i:])
		switch {
		case r >= '0' && r <= '9':
			n.mant = n.mant*10 + int64(r-'0')
			run++
			if n.mant > 0 {
				digits++
			}
		case r == rune(group), r == ' ', r == '\'', r == '’', r == '\u202f', r == '\u2009':
			// 1,234,567 and 12,34,567 are both in use; 12,34 is neither.
			if run == 0 || run > 3 || groups > 0 && run < 2 {
				return number{}, broken
			}
			groups, run = groups+1, 0
		default:
			return number{}, broken
		}
		if digits > 12 {
			return number{}, broken
		}
		i += w
	}
	if groups > 0 && run != 3 {
		return number{}, broken
	}
	for i := 0; i < len(frac); i++ {
		if frac[i] < '0' || frac[i] > '9' {
			return number{}, broken
		}
		if n.scale < 6 {
			n.mant, n.scale = n.mant*10+int64(frac[i]-'0'), n.scale+1
		}
	}
	if whole == "" && frac == "" {
		return number{}, broken
	}
	if neg {
		n.mant = -n.mant
	}
	return n, good
}

// decimalSign says which sign a value shows to be the decimal one: '.', ','
// or 0 when it could be either, as in 1,234.
func decimalSign(s string, quantity bool) byte {
	if isBlank(s) || len(s) > 48 {
		return 0
	}
	s, _, _, ok := core(nepali.Replace(s), quantity)
	if !ok {
		return 0
	}
	commas, dots := strings.Count(s, ","), strings.Count(s, ".")
	i, j := strings.LastIndexByte(s, ','), strings.LastIndexByte(s, '.')
	switch {
	case commas > 0 && dots > 0:
		if i > j && commas == 1 {
			return ','
		}
		if j > i && dots == 1 {
			return '.'
		}
	case commas > 1:
		return '.'
	case dots > 1:
		return ','
	case commas == 1 && (len(s)-i-1 != 3 || s[:i] == "0" || i == 0):
		return ','
	case dots == 1 && (len(s)-j-1 != 3 || s[:j] == "0" || j == 0):
		return '.'
	}
	return 0
}

// to gives the number in units of 1/10^decimals, a half rounded away from
// zero. ok is false for a number too large to believe.
func (n number) to(decimals int) (int64, bool) { return times(n, 1, 0, decimals) }

// times gives n * by / 10^byScale in units of 1/10^decimals.
func times(n number, by int64, byScale, decimals int) (int64, bool) {
	neg := (n.mant < 0) != (by < 0)
	a, b := uint64(max(n.mant, -n.mant)), uint64(max(by, -by))
	shift := n.scale + byScale - decimals
	if shift < 0 {
		hi, lo := bits.Mul64(a, pow10[-shift])
		if hi != 0 {
			return 0, false
		}
		a, shift = lo, 0
	}
	d := pow10[shift]
	hi, lo := bits.Mul64(a, b)
	lo, carry := bits.Add64(lo, d/2, 0)
	if hi += carry; hi >= d {
		return 0, false
	}
	q, _ := bits.Div64(hi, lo, d)
	if q > maxAmount {
		return 0, false
	}
	if neg {
		return -int64(q), true
	}
	return int64(q), true
}

// day is a date as written. Until the order is known, a date in numbers
// keeps its first two parts in a and b.
type day struct {
	y, m, d int
	a, b    int
	clock   bool // a time of day follows
}

// unsettled is a date that can be read both ways, with a different result.
func (d day) unsettled() bool { return d.a > 0 && d.a <= 12 && d.b <= 12 && d.a != d.b }

func (d day) at(dayFirst bool, loc *time.Location) (time.Time, bool) {
	m, dd := d.m, d.d
	if d.a > 0 {
		m, dd = d.a, d.b
		if dayFirst != (max(d.a, d.b) > 12 && (d.a > 12) != dayFirst) {
			m, dd = d.b, d.a
		}
	}
	t := time.Date(d.y, time.Month(m), dd, 0, 0, 0, 0, loc)
	return t, d.y >= 1990 && d.y < 2100 && m >= 1 && m <= 12 && t.Day() == dd && int(t.Month()) == m
}

var months = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	"january": 1, "february": 2, "march": 3, "april": 4, "june": 6, "july": 7, "august": 8, "sept": 9, "september": 9, "october": 10, "november": 11, "december": 12}

var weekdays = set(`mon tue tues wed thu thur thurs fri sat sun monday tuesday wednesday thursday friday saturday sunday`)

// dateAt reads the date that s starts with and says how long it is.
func dateAt(s string) (d day, n int, ok bool) {
	var part [3]string
	var kind [3]byte // '0' digits, 'a' letters
	for i := range part {
		if i > 0 {
			gap := n
			for n < len(s) && n-gap < 3 && strings.IndexByte("/-. ,", s[n]) >= 0 {
				n++
			}
			if n == gap && kind[i-1] == '0' && (n >= len(s) || !letter(s[n])) {
				return d, 0, false
			}
		}
		start := n
		for n < len(s) && digit(s[n]) {
			n++
		}
		if kind[i] = '0'; n == start {
			for n < len(s) && letter(s[n]) {
				n++
			}
			kind[i] = 'a'
		}
		if part[i] = s[start:n]; n == start || n-start > 9 {
			return d, 0, false
		}
		if i == 0 && kind[0] == '0' && n == 8 { // 20261201
			d.y, d.m, d.d = atoi(s[:4]), atoi(s[4:6]), atoi(s[6:8])
			_, ok = d.at(false, time.UTC)
			return d, n, ok
		}
		// 1st, 2nd, 3rd, 4th
		if kind[i] == '0' && n+2 <= len(s) && (n+2 == len(s) || !letter(s[n+2])) {
			switch strings.ToLower(s[n : n+2]) {
			case "st", "nd", "rd", "th":
				n += 2
			}
		}
	}
	if n < len(s) && digit(s[n]) {
		return d, 0, false
	}
	month := func(i int) int {
		if kind[i] == 'a' {
			return months[strings.ToLower(part[i])]
		}
		return 0
	}
	small := func(i int) int { // a day or month in digits
		if kind[i] == '0' && len(part[i]) <= 2 {
			return atoi(part[i])
		}
		return 0
	}
	year := func(i int) int {
		switch {
		case kind[i] == '0' && len(part[i]) == 4:
			return atoi(part[i])
		case kind[i] == '0' && len(part[i]) == 2 && atoi(part[i]) < 80:
			return 2000 + atoi(part[i])
		}
		return 0
	}
	switch {
	case len(part[0]) == 4 && kind[0] == '0':
		d.y, d.m, d.d = atoi(part[0]), max(small(1), month(1)), small(2)
	case month(0) > 0:
		d.y, d.m, d.d = year(2), month(0), small(1)
	case month(1) > 0:
		d.y, d.m, d.d = year(2), month(1), small(0)
	default:
		d.y, d.a, d.b = year(2), small(0), small(1)
		if d.a == 0 || d.b == 0 {
			return d, 0, false
		}
	}
	_, ok = d.at(false, time.UTC)
	return d, n, ok
}

func digit(c byte) bool  { return c >= '0' && c <= '9' }
func letter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func atoi(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

var zoned = []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 Z07:00", "2006-01-02 15:04:05 -0700", "2006-01-02T15:04:05-0700", "2006-01-02 15:04:05 MST"}

// readDate reads a cell that holds a date, with or without a time. loc may
// be nil. A time with its own zone gives the day it was at loc.
func readDate(s string, loc *time.Location) (day, bool) {
	if len(s) < 5 || len(s) > 48 {
		return day{}, false
	}
	if d, ok := serial(s); ok {
		return d, true
	}
	if i := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }); i > 0 && weekdays[strings.ToLower(s[:i])] {
		s = strings.TrimLeft(s[i:], "., ")
	}
	d, n, ok := dateAt(s)
	if !ok {
		return d, false
	}
	rest := strings.TrimLeft(s[n:], " ,-")
	if len(rest) > 1 && (rest[0] == 'T' || rest[0] == 't') && digit(rest[1]) {
		rest = rest[1:]
	}
	switch i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); {
	case rest == "":
		return d, true
	case weekdays[strings.ToLower(strings.Trim(rest, "()"))]:
		return d, true
	case i < 1 || i > 2: // not a time
		return d, false
	case rest[i] != ':' && rest[i] != ' ' && !letter(rest[i]):
		return d, false
	}
	d.clock = true
	if loc != nil && d.a == 0 && len(s) > 18 && s[4] == '-' {
		if c := s[len(s)-1]; c == 'Z' || strings.HasSuffix(s, "UTC") || strings.LastIndexAny(s, "+-") > 10 {
			for _, layout := range zoned {
				if t, err := time.Parse(layout, s); err == nil {
					y, m, dd := t.In(loc).Date()
					d.y, d.m, d.d = y, int(m), dd
					break
				}
			}
		}
	}
	return d, true
}

// serial reads the day number a spreadsheet stores for a date.
func serial(s string) (day, bool) {
	whole, frac, clock := strings.Cut(s, ".")
	if len(whole) != 5 {
		return day{}, false
	}
	for _, p := range []string{whole, frac} {
		for i := 0; i < len(p); i++ {
			if !digit(p[i]) {
				return day{}, false
			}
		}
	}
	n := atoi(whole)
	if n < 32874 || n > 73050 { // 1990 to 2099
		return day{}, false
	}
	y, m, d := time.Date(1899, 12, 30+n, 0, 0, 0, 0, time.UTC).Date()
	return day{y: y, m: int(m), d: d, clock: clock && strings.Trim(frac, "0") != ""}, true
}

// readCode gives a barcode or item number as it stands. lost is true for
// one whose digits a spreadsheet already threw away.
func readCode(s string, isNumber bool) (code string, lost bool) {
	s = oneLine(strings.TrimPrefix(s, "'"))
	if s == "" || isBlank(s) || s[0] == '#' && strings.HasSuffix(s, "!") {
		return "", false
	}
	if i := strings.IndexAny(s, "eE"); i > 0 && i+1 < len(s) {
		mant, exp := s[:i], s[i+1:]
		if all(strings.TrimPrefix(exp, "+")) && (exp[0] == '+' || strings.ContainsAny(mant, ".,")) && all(strings.NewReplacer(".", "", ",", "").Replace(mant)) {
			return "", true // 1.23457E+11
		}
	}
	if whole, ok := strings.CutSuffix(s, ".0"); ok && all(whole) {
		s = whole
	}
	if isNumber && len(s) > 15 && all(s) {
		return "", true // a stored number keeps fifteen digits
	}
	return s, false
}

func all(s string) bool {
	for i := 0; i < len(s); i++ {
		if !digit(s[i]) {
			return false
		}
	}
	return s != ""
}

// oneLine joins the lines of a text and cuts one that is far too long.
func oneLine(s string) string {
	if strings.ContainsAny(s, "\n\t\r") || strings.Contains(s, "  ") {
		s = strings.Join(strings.Fields(s), " ")
	}
	const most = 300
	if len(s) <= most {
		return s
	}
	n := most
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// personal says that a value looks like an email address, a phone number or
// a payment card.
func personal(s string) bool {
	if at := strings.IndexByte(s, '@'); at > 0 && strings.IndexByte(s[at:], '.') > 1 && !strings.Contains(s, " ") {
		return true
	}
	if masked(s) {
		return true
	}
	var d []byte
	var groups []int // digits between the marks
	run := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case digit(c):
			d = append(d, c)
			run++
		case c == '-' || c == ' ' || c == '(' || c == ')' || c == '+' || c == '.':
			if run > 0 {
				groups, run = append(groups, run), 0
			}
		default:
			return false
		}
	}
	groups = append(groups, run)
	if len(d) == 15 || len(d) == 16 {
		return card(string(d))
	}
	n := len(groups)
	return (len(d) == 10 && n == 3 || len(d) == 11 && n == 4 && d[0] == '1') && groups[n-1] == 4 && groups[n-2] == 3
}

// masked is a card number with all but its end hidden, as in ****1234.
func masked(s string) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i] | 0x20; {
		case s[i] == '*' || c == 'x' || s[i] == '#':
			run++
		case digit(s[i]) && run >= 4:
			return true
		case s[i] != ' ' && s[i] != '-':
			run = 0
		}
	}
	return false
}

// card says that 15 or 16 digits pass the check every payment card passes.
func card(d string) bool {
	if d[0] < '2' || d[0] > '6' {
		return false
	}
	sum := 0
	for i := range len(d) {
		n := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}

// withoutPeople takes payment card numbers and email addresses out of a
// product's or category's text.
func withoutPeople(s string) string {
	if strings.Contains(s, "@") {
		s = strings.Join(slices.DeleteFunc(strings.Fields(s), func(w string) bool {
			at := strings.IndexByte(w, '@')
			return at > 0 && strings.Contains(w[at:], ".")
		}), " ")
	}
	return strings.TrimSpace(withoutCards(s))
}

// withoutCards takes payment card numbers out of a product's text.
func withoutCards(s string) string {
	for i := 0; i < len(s); i++ {
		if !digit(s[i]) {
			continue
		}
		var d []byte
		end := i
		for j := i; j < len(s) && (digit(s[j]) || s[j] == ' ' || s[j] == '-'); j++ {
			if digit(s[j]) {
				d, end = append(d, s[j]), j+1
			}
		}
		if (len(d) == 15 || len(d) == 16) && card(string(d)) {
			return strings.TrimSpace(s[:i]) + " " + withoutCards(strings.TrimSpace(s[end:]))
		}
		i = end
	}
	return s
}
