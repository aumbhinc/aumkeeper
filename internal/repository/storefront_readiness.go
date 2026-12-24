package repository

// Storefront launch checklist (Operation Aum Alive, pilot commercial
// activation): what an owner still has to do before customers can find the
// store, know where to collect an order and reach the business. It reads
// only; it never changes a setting or a price.

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// StorefrontCheck is one line of the launch checklist. Required items block
// "ready"; the others are recommended.
type StorefrontCheck struct {
	Key      string
	Label    string
	Hint     string // what to do when it is not done
	Href     string // where to do it
	Done     bool
	Required bool
}

// PriceWarning is a product for sale online whose price looks wrong. It is
// a prompt to check, never a change: the owner decides.
type PriceWarning struct {
	ProductID  int
	Name       string
	PriceCents int64
	CostCents  int64
	Reason     string
}

// StorefrontReadiness is the checklist and the price warnings.
type StorefrontReadiness struct {
	Checks   []StorefrontCheck
	Warnings []PriceWarning
	Live     bool
	Currency string // of the warnings' prices
}

// Required returns how many required checks are done, of how many.
func (r StorefrontReadiness) Required() (done, total int) {
	for _, c := range r.Checks {
		if c.Required {
			total++
			if c.Done {
				done++
			}
		}
	}
	return done, total
}

// DoneCount and TotalCount are Required's numbers, for templates.
func (r StorefrontReadiness) DoneCount() int  { d, _ := r.Required(); return d }
func (r StorefrontReadiness) TotalCount() int { _, t := r.Required(); return t }

// Ready reports whether every required check is done.
func (r StorefrontReadiness) Ready() bool {
	done, total := r.Required()
	return done == total
}

// TaxAsked reports whether the owner still has to say what tax online orders
// charge. The page keeps asking after everything required is done.
func (r StorefrontReadiness) TaxAsked() bool {
	for _, c := range r.Checks {
		if c.Key == "tax" {
			return !c.Done
		}
	}
	return false
}

// Next is the first required check not done, then the first recommended
// one, or nil when everything is done.
func (r StorefrontReadiness) Next() *StorefrontCheck {
	for _, required := range []bool{true, false} {
		for i := range r.Checks {
			if r.Checks[i].Required == required && !r.Checks[i].Done {
				return &r.Checks[i]
			}
		}
	}
	return nil
}

// minPlausiblePriceCents: an online price under this is flagged as a
// possible typo (for example $0.01 entered for $1.00).
const minPlausiblePriceCents = 50

// LoadStorefrontReadiness builds the checklist for a workspace. A workspace
// without a storefront gets the full list with nothing done.
func LoadStorefrontReadiness(ctx context.Context, db CommerceDB, workspaceID int) (StorefrontReadiness, error) {
	s, err := OwnerStorefront(ctx, db, workspaceID)
	exists := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		s, err = Storefront{WorkspaceID: workspaceID}, nil
	}
	if err != nil {
		return StorefrontReadiness{}, err
	}
	var forSale, inStock int
	var code string
	var tax domain.SaleTax
	var country, taxName string
	var taxAnswered bool
	if err := db.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE stock_quantity > 0),
			(SELECT currency FROM workspaces WHERE id=$1),
			(SELECT sales_tax_rate::float8 FROM workspaces WHERE id=$1),
			(SELECT prices_include_tax FROM workspaces WHERE id=$1),
			(SELECT country FROM workspaces WHERE id=$1),
			(SELECT tax_name FROM workspaces WHERE id=$1),
			EXISTS (SELECT 1 FROM business_finance_settings WHERE workspace_id=$1
				AND (confirmed_at IS NOT NULL OR tax_registration = 'not_registered')) FROM products
		WHERE workspace_id=$1 AND online_published AND status='active' AND online_price IS NOT NULL
	`, workspaceID).Scan(&forSale, &inStock, &code, &tax.Rate, &tax.Inclusive, &country, &taxName, &taxAnswered); err != nil {
		return StorefrontReadiness{}, err
	}
	hours := false
	if exists && s.Slug != "" {
		sched, err := LoadPickupSchedule(ctx, db, s, time.Now())
		if err != nil {
			return StorefrontReadiness{}, err
		}
		hours = len(sched.Hours) > 0
	}
	r := StorefrontReadiness{Live: s.Enabled, Currency: code}
	taxInline := currency.TaxFor(country, taxName, "").Inline()
	r.Checks = []StorefrontCheck{
		{Key: "name", Label: "Store name and web address", Hint: "Name your store and pick its web address.",
			Href: "/online-store#store-details", Done: exists && s.Slug != "" && s.DisplayName != "", Required: true},
		{Key: "address", Label: "Public pickup address", Hint: "Tell customers where to collect their orders.",
			Href: "/online-store#store-details", Done: s.PickupAddress != "", Required: true},
		{Key: "contact", Label: "Phone or email for customers", Hint: "Add a public phone number or contact email so customers can reach you.",
			Href: "/online-store#store-details", Done: s.PublicPhone != "" || s.ContactEmail != "", Required: true},
		{Key: "hours", Label: "Pickup hours", Hint: "Set the hours you hand over orders, so customers know when to come.",
			Href: "/online-store#pickup", Done: hours, Required: true},
		{Key: "products", Label: "Products for sale online", Hint: "Choose at least one product, in stock, for customers to order.",
			Href: "/online-store/products", Done: inStock > 0, Required: true},
		// A rate of 0 can mean "none, on purpose" or "never asked" (#1459).
		// Confirming the settings, or saying the business isn't registered,
		// is the first. Nothing here says whether tax is due.
		{Key: "tax", Label: "Tax on online orders", Hint: "Online orders charge no " + taxInline + " until you set a rate. Set yours, or confirm that you charge none.",
			Href: "/settings/business", Done: tax.Rate > 0 || taxAnswered},
		{Key: "logo", Label: "Store logo", Hint: "Upload your logo so customers recognize your store.",
			Href: "/online-store#store-branding", Done: s.HasLogo},
		{Key: "banner", Label: "Store banner", Hint: "Add a banner photo of your shop or products.",
			Href: "/online-store#store-branding", Done: s.HasBanner},
		{Key: "live", Label: "Store is live", Hint: "Put your store live when the items above are done.",
			Href: "/online-store#store-state", Done: s.Enabled, Required: true},
	}
	if forSale == 0 {
		return r, nil
	}
	// Cost is compared with what the business keeps of the price (#1339). The
	// query narrows to prices that could be under it; tax.Net decides, at the
	// rate of the product's own tax category if it has one (#1536).
	rows, err := db.Query(ctx, `
		SELECT p.id, p.name, (p.online_price*100)::bigint, (p.cost*100)::bigint, COALESCE(c.rate, $3::numeric)::float8
		FROM products p LEFT JOIN tax_categories c ON c.workspace_id=p.workspace_id AND c.id=p.tax_category_id
		WHERE p.workspace_id=$1 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL
		AND (p.online_price*100 < $2 OR (p.cost > 0 AND p.online_price*100 < p.cost*(100+CASE WHEN $4 THEN COALESCE(c.rate, $3::numeric) ELSE 0 END)+1))
		ORDER BY p.id
	`, workspaceID, minPlausiblePriceCents, tax.Rate, tax.Inclusive)
	if err != nil {
		return StorefrontReadiness{}, err
	}
	defer rows.Close()
	for len(r.Warnings) < 20 && rows.Next() {
		var w PriceWarning
		if err := rows.Scan(&w.ProductID, &w.Name, &w.PriceCents, &w.CostCents, &tax.Rate); err != nil {
			return StorefrontReadiness{}, err
		}
		switch {
		case w.CostCents > 0 && domain.Cents(tax.Net(domain.Dollars(w.PriceCents))) < w.CostCents:
			w.Reason = "below what it costs you"
		case w.PriceCents < minPlausiblePriceCents:
			w.Reason = "unusually low"
		default:
			continue
		}
		r.Warnings = append(r.Warnings, w)
	}
	return r, rows.Err()
}
