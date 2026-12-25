package handlers

import (
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
)

// catalogIssue is one thing an owner should look at before a product goes
// online. Blocking issues stop the product being sold; warnings do not.
type catalogIssue struct {
	Blocking bool
	Message  string
	// Link is where the owner fixes it. "#price-ID" stays on the page;
	// otherwise it is the product's own page.
	Link, LinkText string
}

type catalogCheck struct {
	ID         int
	PriceCents int64
	Stock      int
	HasPhoto   bool
	Published  bool
	// Pickup is whether the product is offered for pickup, the only way
	// an online order is taken today. A published product without it is
	// show only, unless it takes quote requests.
	Pickup bool
	// Inquiry is whether customers can ask for a quote (#1192 WP06). Such
	// an item needs no pickup and may have no price ("price on request").
	Inquiry bool
	// SameName counts other active products in the workspace with the same
	// name (ignoring case). Duplicate SKUs and barcodes cannot happen: the
	// database refuses them.
	SameName int
	// Look is what an unmarked product that isn't online yet looks like,
	// when that may need an age limit (#1594).
	Look domain.AgeLook
}

// catalogIssues lists what is wrong with one product, blocking first.
func catalogIssues(c catalogCheck) []catalogIssue {
	product := fmt.Sprintf("/products/%d", c.ID)
	var blocking, warn []catalogIssue
	if c.PriceCents <= 0 && !c.Inquiry {
		blocking = append(blocking, catalogIssue{true, "No online price. Customers can't order it.", fmt.Sprintf("#price-%d", c.ID), "Set a price"})
	}
	if c.Published && !c.Pickup && !c.Inquiry {
		// An owner may choose this (#1499), so it is a check, not a fix.
		warn = append(warn, catalogIssue{false, "Show only. Customers can see it but can't order it or ask for a quote.", fmt.Sprintf("#mode-%d", c.ID), "Change how it's sold"})
	}
	if c.Look != "" {
		warn = append(warn, catalogIssue{false, fmt.Sprintf("Looks like %s. It stays out when you add many products at once.", c.Look), product + "#age", "Check its age limit"})
	}
	if c.SameName > 0 {
		warn = append(warn, catalogIssue{false, fmt.Sprintf("%d other product%s share this name, so customers may not tell them apart.", c.SameName, pluralS(c.SameName)), product, "Rename it"})
	}
	if c.Stock <= 0 && !(c.Inquiry && !c.Pickup) {
		warn = append(warn, catalogIssue{false, "AumKeeper has no stock for it. Customers can see it but can't order it.", product, "Update stock"})
	}
	if !c.HasPhoto {
		warn = append(warn, catalogIssue{false, "No photo. Products with a photo are easier to choose.", product, "Add a photo"})
	}
	return append(blocking, warn...)
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// storeCheck is what the owner has set up for the store as a whole.
type storeCheck struct {
	Exists       bool
	LegacyPickup bool // a live store that took pickup before addresses were required
	PickupPaused bool
	Address      string
	Phone, Email string
}

// storeIssues lists what is missing from the store itself, blocking first.
// Product issues are separate: these apply to every product.
func storeIssues(s storeCheck) []catalogIssue {
	if !s.Exists {
		return []catalogIssue{{true, "Your store isn't set up yet, so there is nothing for customers to open.", "/online-store", "Set up your store"}}
	}
	var blocking, warn []catalogIssue
	if s.PickupPaused {
		blocking = append(blocking, catalogIssue{true, "Pickup orders are paused. Customers can't order until you resume.", "/online-store#pickup", "Resume pickup"})
	}
	if strings.TrimSpace(s.Address) == "" {
		msg := "No pickup address. Customers don't know where to collect their orders."
		if s.LegacyPickup {
			warn = append(warn, catalogIssue{false, msg, "/online-store#store-details", "Add an address"})
		} else {
			blocking = append(blocking, catalogIssue{true, msg, "/online-store#store-details", "Add an address"})
		}
	}
	if strings.TrimSpace(s.Phone) == "" && strings.TrimSpace(s.Email) == "" {
		warn = append(warn, catalogIssue{false, "No phone or email. Customers have no way to ask you a question.", "/online-store#store-details", "Add contact details"})
	}
	return append(blocking, warn...)
}
