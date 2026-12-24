package domain

import (
	"strings"

	"aumkeeper/internal/currency"
)

// The owner's canonical wording of the plan offer (#731), used by every
// customer-facing page once early access ends:
//
//	Free forever. The first month of Intelligent is included for new
//	eligible customers. After that, continue on Free or choose Intelligent
//	at $69/month. Specialist is $690/week per location. No automatic
//	charges and no credit card required. Your business data and manual
//	functions stay.
//
// Specialist is charged per location, and docs/commercial-playbook.md
// requires its customer-facing price to say per week per location (#1299),
// so SpecialistPrice carries "per location" wherever it is shown.
//
// The sentences are built here, next to the plan catalog, and the amounts
// are read from it, so no page types a price and no two pages can drift.
const (
	OfferFree     = "Free forever."
	OfferIncluded = "The first month of Intelligent is included for new eligible customers."
	OfferPromise  = "No automatic charges and no credit card required. Your business data and manual functions stay."
	// SpecialistNotYet marks Specialist wherever its price is stated:
	// on-site and remote support are not available today.
	SpecialistNotYet = "Specialist is not available yet."
)

// rateLabel is a rate as customers read it: "$69/month", or "US$69/month"
// for a business that uses another currency (#1343).
func rateLabel(r BillingRate, businessCurrency string) string {
	return currency.PlatformFor(businessCurrency).Price(int64(r.UnitCents)) + "/" + string(r.Interval)
}

// planPrice is a plan's price as customers read it: "$69/month".
func planPrice(key, businessCurrency string) string {
	p, ok := PlanByKey(key)
	if !ok {
		return ""
	}
	return rateLabel(p.Rate, businessCurrency)
}

// PublicPlanPrice is a catalog plan's price for a pricing card: "$0" for
// Free, otherwise "$69/month", with "per location" where the plan is
// charged by location. Pricing cards read it so no page types an amount.
func PublicPlanPrice(p PlanOption) string {
	if p.Rate.UnitCents == 0 {
		return currency.PlatformFor("").Price(0)
	}
	s := rateLabel(p.Rate, "")
	if p.PerLocation {
		s += " per location"
	}
	return s
}

// PublicPlanIncludes is what a pricing card lists for a plan. The remote
// professional support line is left out: there is no request step in the product
// yet, so a public page must not offer it (#731).
func PublicPlanIncludes(p PlanOption) []string {
	out := make([]string, 0, len(p.Includes))
	for _, line := range p.Includes {
		if line != RemoteSupportLine {
			out = append(out, line)
		}
	}
	return out
}

// IntelligentPrice is "$69/month", from the catalog.
func IntelligentPrice() string { return planPrice(PlanIntelligent, "") }

// SpecialistPrice is "$690/week per location", from the catalog: the same
// text as Specialist's pricing card, so no surface states it without
// "per location" (#1299).
func SpecialistPrice() string {
	p, ok := PlanByKey(PlanSpecialist)
	if !ok {
		return ""
	}
	return PublicPlanPrice(p)
}

// OfferAfter says what happens once the included month ends.
func OfferAfter() string { return OfferAfterFor("") }

// OfferAfterFor is OfferAfter as a signed-in business reads it.
func OfferAfterFor(businessCurrency string) string {
	return "After that, continue on Free or choose Intelligent at " + planPrice(PlanIntelligent, businessCurrency) + "."
}

// OfferSpecialist states Specialist's price.
func OfferSpecialist() string { return "Specialist is " + SpecialistPrice() + "." }

// OfferCopy is the canonical offer, word for word.
func OfferCopy() string {
	return strings.Join([]string{OfferFree, OfferIncluded, OfferAfter(), OfferSpecialist(), OfferPromise}, " ")
}

// OfferCopyBrief is the canonical offer without the Specialist price, for
// sign-up forms and banners that do not mention Specialist today.
func OfferCopyBrief() string {
	return strings.Join([]string{OfferFree, OfferIncluded, OfferAfter(), OfferPromise}, " ")
}

// OfferCopyNote is the canonical offer followed by the note that
// Specialist is not available yet, for pages that state its price.
func OfferCopyNote() string { return OfferCopy() + " " + SpecialistNotYet }

// SignInEmailNewLine is the sign-in email's line for someone new to
// AumKeeper. It says what the site says: free early access while it lasts,
// then the canonical offer (#731), so the first email after sign-up never
// promises a "free month" the site does not.
func SignInEmailNewLine() string {
	const lead = "New to AumKeeper? After the link you'll name your business. "
	if EarlyAccess {
		return lead + "Free during early access, every feature, no card needed."
	}
	return lead + OfferFree + " " + OfferIncluded + " No automatic charges and no credit card required."
}

// DocumentFooterButton is the button on the footer of shared PDFs (invoices,
// catalogs). "Start free" is true while early access lasts and after it, and
// matches the sign-up button on the website.
const DocumentFooterButton = "Start free"
