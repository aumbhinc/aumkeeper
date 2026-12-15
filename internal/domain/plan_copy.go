package domain

import (
	"fmt"
	"strings"
)

// The owner's canonical wording of the plan offer (#731), used by every
// customer-facing page once early access ends:
//
//	Free forever. The first month of Intelligent is included for new
//	eligible customers. After that, continue on Free or choose Intelligent
//	at $69/month. Specialist is $690/week. No automatic charges and no
//	credit card required. Your business data and manual functions stay.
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

// planPrice is a plan's price as customers read it: "$69/month".
func planPrice(key string) string {
	p, ok := PlanByKey(key)
	if !ok {
		return ""
	}
	c := p.Rate.UnitCents
	if c%100 == 0 {
		return fmt.Sprintf("$%d/%s", c/100, p.Rate.Interval)
	}
	return fmt.Sprintf("$%d.%02d/%s", c/100, c%100, p.Rate.Interval)
}

// IntelligentPrice is "$69/month", from the catalog.
func IntelligentPrice() string { return planPrice(PlanIntelligent) }

// SpecialistPrice is "$690/week", from the catalog.
func SpecialistPrice() string { return planPrice(PlanSpecialist) }

// OfferAfter says what happens once the included month ends.
func OfferAfter() string {
	return "After that, continue on Free or choose Intelligent at " + IntelligentPrice() + "."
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
