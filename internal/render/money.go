package render

import "aumkeeper/internal/currency"

// USD formats v as dollars with thousands separators:
// 1234.5 → "$1,234.50", -12 → "-$12.00".
func USD(v float64) string { return currency.For("USD").Format(v) }
