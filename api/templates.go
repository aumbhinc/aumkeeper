package api

import (
	"fmt"
	"html/template"
	"log"
	"os"
	"strconv"
	"strings"

	"aumkeeper/internal/adtag"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/render"

	"aumkeeper/internal/domain"
)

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

// PublicAssistantEnabled reports whether the website helper is on: a
// Claude API key is set and PUBLIC_ASSISTANT is not "off".
func PublicAssistantEnabled() bool {
	return strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" && os.Getenv("PUBLIC_ASSISTANT") != "off"
}

// TaskTimingEnabled reports whether consented task timing is on
// (TASK_TIMING=on), the same setting that opens /measure (#1224).
func TaskTimingEnabled() bool { return os.Getenv("TASK_TIMING") == "on" }

// FuncMap returns reusable template helpers for all templates.
func FuncMap() template.FuncMap {
	return template.FuncMap{
		// supportEmail is where customers write for help: SUPPORT_EMAIL,
		// or SALES_EMAIL until a separate inbox exists. "" hides it.
		// adsTag and adsSignupConversion render the Google Ads tag (see
		// internal/adtag); both are empty until GOOGLE_ADS_TAG_ID is set.
		"adsTag":              adtag.Tag,
		"adsSignupConversion": adtag.SignupConversion,
		"supportEmail":        SupportEmail,
		// cardPayments: online card checkout (Stripe) is configured.
		"cardPayments": CardPaymentsEnabled,
		// publicAssistant: the website helper is on (issue 595).
		"publicAssistant": PublicAssistantEnabled,
		// taskTiming: consented task timing is on (TASK_TIMING=on, staging
		// only, #1224), so app pages load its timing bar script.
		"taskTiming": TaskTimingEnabled,
		// earlyAccess hides trial and pricing text while AumKeeper is free.
		"earlyAccess": func() bool { return domain.EarlyAccess },
		// The owner's canonical plan offer, from the plan catalog (#731).
		// Pages use these for their early-access-off wording.
		"offerBrief": domain.OfferCopyBrief,
		"offerAfter": domain.OfferAfter,
		// The same, for a signed-in business: "US$" when it uses another
		// currency (#1343).
		"offerAfterFor": domain.OfferAfterFor,
		"offerPromise":  func() string { return domain.OfferPromise },
		// The plan catalog for pricing cards: prices and lists come from it.
		"planCatalog":      domain.Catalog,
		"planPriceLabel":   domain.PublicPlanPrice,
		"planIncludes":     domain.PublicPlanIncludes,
		"specialistNotYet": func() string { return domain.SpecialistNotYet },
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

		// currency helper: format a business amount. Here it is US dollars;
		// CurrencyTemplates gives each other currency its own copy (#1334).
		// Usage: {{ currency 1234.56 }} → $1,234.56
		"currency": formatUSD,
		// currencySymbol is what a money field shows before the amount:
		// "$" here, "Rs " in a business that uses Nepalese rupees.
		// Usage: <span class="pre">{{ currencySymbol }}</span>
		"currencySymbol": usd.symbol,
		// currencySign is the symbol alone, for a label: "Price ($)",
		// "Price (Rs)".
		"currencySign": usd.sign,
		// currencyWhole writes a whole amount: {{ currencyWhole 0 }} → $0.
		"currencyWhole": usd.whole,

		// inlineTax writes a tax name inside a sentence: "sales tax", "VAT".
		"inlineTax": currency.InlineTaxName,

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

// CurrencyFuncs are the helpers that print a business's amounts in c.
func CurrencyFuncs(c currency.Currency) template.FuncMap {
	h := moneyHelpers{c}
	return template.FuncMap{
		"currency":       c.Format,
		"currencySymbol": h.symbol,
		"currencySign":   h.sign,
		"currencyWhole":  h.whole,
	}
}

// CurrencyTemplates copies the parsed templates once for each registered
// currency other than US dollars, with that currency's helpers, so a page
// renders a business's amounts in its own currency (#1334). Call it after
// parsing and before any template runs: html/template refuses to copy a
// template that has already been executed. US dollars keep the original
// set, so US pages are unchanged.
func CurrencyTemplates(t *template.Template) (map[string]*template.Template, error) {
	out := map[string]*template.Template{}
	for _, c := range currency.All() {
		if c.Code == currency.DefaultCode {
			continue
		}
		clone, err := t.Clone()
		if err != nil {
			return nil, fmt.Errorf("templates for %s: %w", c.Code, err)
		}
		out[c.Code] = clone.Funcs(CurrencyFuncs(c))
	}
	return out, nil
}

// moneyHelpers are the symbol helpers for one currency. Every symbol comes
// from the currency registry, never from a literal here (#1344's check).
type moneyHelpers struct{ c currency.Currency }

// usd are the helpers of the default set: US dollars.
var usd = moneyHelpers{currency.For(currency.DefaultCode)}

func (h moneyHelpers) symbol() string { return h.c.Symbol }
func (h moneyHelpers) sign() string   { return strings.TrimSpace(h.c.Symbol) }

// whole writes a whole amount as the symbol then the digits, ungrouped:
// "$0", "Rs 0".
func (h moneyHelpers) whole(v int64) string { return h.c.Symbol + strconv.FormatInt(v, 10) }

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
