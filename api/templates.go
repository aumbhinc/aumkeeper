package api

import (
	"html/template"
	"log"
	"os"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// LaunchFreeUntilLabel is the free launch special's last day, such as
// "March 31, 2027", or "" when no special is open now.
func LaunchFreeUntilLabel() string {
	if !domain.LaunchSpecialActive(time.Now()) {
		return ""
	}
	return domain.LaunchFreeUntil.AddDate(0, 0, -1).Format("January 2, 2006")
}

// CardPaymentsEnabled reports whether online card checkout is set up, so
// public pages only offer card payment when customers can actually use it.
func CardPaymentsEnabled() bool {
	for _, k := range []string{"STRIPE_SECRET_KEY", "STRIPE_PRICE_ID", "STRIPE_WEBHOOK_SECRET", "BASE_URL"} {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			return false
		}
	}
	return true
}

// FuncMap returns reusable template helpers for all templates.
func FuncMap() template.FuncMap {
	return template.FuncMap{
		// supportEmail is where customers write for help: SUPPORT_EMAIL,
		// or SALES_EMAIL until a separate inbox exists. "" hides it.
		"supportEmail": SupportEmail,
		// launchFreeUntil is the free launch special's last day ("March
		// 31, 2027"), or "" when none is running (LAUNCH_FREE_UNTIL).
		"launchFreeUntil": LaunchFreeUntilLabel,
		// cardPayments: online card checkout (Stripe) is configured.
		"cardPayments": CardPaymentsEnabled,
		// supportReplyTime is the promised reply time, e.g. "one business
		// day" (SUPPORT_REPLY_TIME). "" leaves the promise out.
		"supportReplyTime": func() string { return strings.TrimSpace(os.Getenv("SUPPORT_REPLY_TIME")) },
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

		// icon helper: an inline SVG icon from internal/render/icons.go
		// Usage: {{ icon "clock" }}
		"icon": render.Icon,

		// neg helper: negate a number, e.g. to show a loss as "−$12.00"
		// Usage: {{ currency (neg .Net) }}
		"neg": func(v float64) float64 { return -v },

		// stars helper: a rating out of five as stars
		// Usage: {{ stars 3.6 }} → ★★★★☆
		"stars": render.Stars,

		// starChoices helper: the values offered for a rating, best first
		// Usage: {{ range starChoices }}…{{ end }}
		"starChoices": render.StarChoices,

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
func formatUSD(v float64) string { return render.USD(v) }

// SupportEmail is the address customers write to for help: SUPPORT_EMAIL,
// falling back to SALES_EMAIL.
func SupportEmail() string {
	if e := strings.TrimSpace(os.Getenv("SUPPORT_EMAIL")); e != "" {
		return e
	}
	return strings.TrimSpace(os.Getenv("SALES_EMAIL"))
}
