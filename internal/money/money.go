// Package money does exact arithmetic on dollar amounts. Amounts are whole
// cents held in an int64, so no float rounding error can creep into pay.
package money

import (
	"errors"
	"strings"
)

// Cents is an amount of money in cents. $18.50 is Cents(1850).
type Cents int64

// ErrFormat is returned for text that is not a plain decimal amount.
var ErrFormat = errors.New("money: enter an amount such as 18.50")

// Parse reads a plain decimal amount such as "18.50", "18" or "$18.5".
// It accepts at most two decimal places and never goes through float64,
// so "18.10" is exactly 1810 cents.
func Parse(s string) (Cents, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "$")
	if s == "" {
		return 0, ErrFormat
	}
	whole, frac, hasFrac := strings.Cut(s, ".")
	if whole == "" || !allDigits(whole) {
		return 0, ErrFormat
	}
	if hasFrac && (frac == "" || len(frac) > 2 || !allDigits(frac)) {
		return 0, ErrFormat
	}
	if len(whole) > 12 { // keeps the result well inside int64
		return 0, ErrFormat
	}
	var c int64
	for _, d := range whole {
		c = c*10 + int64(d-'0')
	}
	c *= 100
	if hasFrac {
		if len(frac) == 1 {
			frac += "0"
		}
		c += int64(frac[0]-'0')*10 + int64(frac[1]-'0')
	}
	return Cents(c), nil
}

// Hours is a duration in hundredths of an hour: 7.25 hours is Hours(725).
type Hours int64

// Gross returns rate × hours, rounded half away from zero to the cent.
// The rate is cents per hour and hours are in hundredths.
func Gross(rate Cents, hours Hours) Cents {
	// rate (cents) × hours/100 (hours) gives cents; divide by 100 to round.
	num := int64(rate) * int64(hours)
	return Cents(roundDiv100(num))
}

// roundDiv100 divides by 100, rounding half away from zero.
func roundDiv100(n int64) int64 {
	if n >= 0 {
		return (n + 50) / 100
	}
	return -((-n + 50) / 100)
}

// String formats the amount as dollars and cents, such as "$1,234.50".
func (c Cents) String() string {
	neg := c < 0
	v := int64(c)
	if neg {
		v = -v
	}
	whole := v / 100
	frac := v % 100
	digits := []byte{}
	for {
		digits = append([]byte{byte('0' + whole%10)}, digits...)
		whole /= 10
		if whole == 0 {
			break
		}
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteByte('$')
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(d)
	}
	b.WriteByte('.')
	b.WriteByte(byte('0' + frac/10))
	b.WriteByte(byte('0' + frac%10))
	return b.String()
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
