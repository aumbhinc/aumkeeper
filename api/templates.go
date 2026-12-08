package api

import (
	"fmt"
	"html/template"
	"log"
	"math"
	"strconv"
	"strings"
)

// FuncMap returns reusable template helpers for all templates.
func FuncMap() template.FuncMap {
	return template.FuncMap{
		// dict helper: create a map for template usage
		// Usage: {{ $m := dict "key1" val1 "key2" val2 }}
		"dict": func(values ...any) map[string]any {
			m := make(map[string]any)
			if len(values)%2 != 0 {
				log.Println("⚠️ dict helper: uneven number of arguments, last key ignored")
			}
			for i := 0; i < len(values)-1; i += 2 {
				key, ok := values[i].(string)
				if !ok {
					log.Printf("⚠️ dict helper: key at index %d is not a string, skipping\n", i)
					continue
				}
				m[key] = values[i+1]
			}
			return m
		},

		// currency helper: format float64 as USD currency
		// Usage: {{ currency 1234.56 }} → $1,234.56
		"currency": formatUSD,

		// neg helper: negate a number, e.g. to show a loss as "−$12.00"
		// Usage: {{ currency (neg .Net) }}
		"neg": func(v float64) float64 { return -v },

		// add1 helper: increment a counter inside a template loop
		// Usage: {{ $n = add1 $n }}
		"add1": func(n int) int { return n + 1 },

		// optional: safe default helper for template data
		// Usage: {{ default "fallback" .SomeValue }}
		"default": func(def any, val any) any {
			if val == nil {
				return def
			}
			return val
		},
	}
}

// formatUSD formats v as dollars with thousands separators:
// 1234.5 → "$1,234.50", -12 → "-$12.00".
func formatUSD(v float64) string {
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
