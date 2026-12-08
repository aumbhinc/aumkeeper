package render

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// USD formats v as dollars with thousands separators:
// 1234.5 → "$1,234.50", -12 → "-$12.00".
func USD(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	cents := int64(math.Round(v * 100))
	digits := strconv.FormatInt(cents/100, 10)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	out := fmt.Sprintf("$%s.%02d", b.String(), cents%100)
	if neg && cents != 0 {
		out = "-" + out
	}
	return out
}
