package handlers

import (
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Promotion banner (#929). It is part of the Studio theme, so it is saved to
// the draft only and reaches customers when the owner publishes. It is words
// only: nothing here reads or changes a price.

// promoFromForm reads the banner fields of the Studio form.
func promoFromForm(get func(string) string) domain.StorePromo {
	return domain.StorePromo{
		Text:   get("promo_text"),
		Link:   get("promo_link"),
		Starts: get("promo_starts"),
		Ends:   get("promo_ends"),
	}
}

// storePromoView is the banner a page shows.
type storePromoView struct {
	Text, Link, Starts, Ends string
	// Scheduled is set in the owner's draft preview when the banner is not
	// showing today, so the owner sees it with a note and customers do not.
	Scheduled bool
}

// applyPromo sets the banner for the page being rendered. Customers (and
// the plain preview) see it only between its dates, by the business's
// calendar; the draft preview always shows it so the owner can review it.
func (v *storefrontView) applyPromo(t domain.StoreTheme, store repository.Storefront, now time.Time) {
	v.Promo = nil
	p := t.Promo
	if p.IsZero() {
		return
	}
	loc := config.Location()
	if store.TimeZone != "" {
		if l, err := time.LoadLocation(store.TimeZone); err == nil {
			loc = l
		}
	}
	active := p.ActiveOn(now.In(loc).Format("2006-01-02"))
	if !active && !v.Draft {
		return
	}
	v.Promo = &storePromoView{Text: p.Text, Link: p.Link, Starts: p.Starts, Ends: p.Ends, Scheduled: !active}
}
