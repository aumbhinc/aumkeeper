package services

import (
	"testing"

	"aumkeeper/internal/billing"
	"aumkeeper/internal/domain"
)

func TestRecurringRate(t *testing.T) {
	weekly := billing.Price{Currency: "usd", UnitAmount: 50000, BillingScheme: "per_unit",
		Recurring: &billing.PriceRecurrence{Interval: "week", IntervalCount: 1, UsageType: "licensed"}}
	if rate, ok := recurringRate(weekly); !ok || rate != (domain.BillingRate{UnitCents: 50000, Interval: domain.BillingWeek}) {
		t.Fatalf("weekly rate: %+v, valid=%t", rate, ok)
	}
	for name, change := range map[string]func(*billing.Price){
		"currency": func(p *billing.Price) { p.Currency = "cad" },
		"tiered":   func(p *billing.Price) { p.BillingScheme = "tiered" },
		"one time": func(p *billing.Price) { p.Recurring = nil },
		"multiweek": func(p *billing.Price) {
			p.Recurring = &billing.PriceRecurrence{Interval: "week", IntervalCount: 2, UsageType: "licensed"}
		},
		"metered": func(p *billing.Price) {
			p.Recurring = &billing.PriceRecurrence{Interval: "week", IntervalCount: 1, UsageType: "metered"}
		},
		"transforms": func(p *billing.Price) { p.TransformQuantity = &struct{}{} },
	} {
		t.Run(name, func(t *testing.T) {
			price := weekly
			change(&price)
			if rate, ok := recurringRate(price); ok {
				t.Fatalf("accepted unsupported price: %+v", rate)
			}
		})
	}
}

func TestStatusFromStripe(t *testing.T) {
	for stripe, want := range map[string]string{
		"active": "active", "trialing": "active", "past_due": "past_due",
		"canceled": "canceled", "unpaid": "canceled", "incomplete_expired": "canceled",
		"paused": "canceled", "incomplete": "", "something_new": "canceled",
	} {
		if got := StatusFromStripe(stripe); got != want {
			t.Errorf("%s -> %q, want %q", stripe, got, want)
		}
	}
}
