package handlers

import "fmt"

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
	// SameName counts other active products in the workspace with the same
	// name (ignoring case). Duplicate SKUs and barcodes cannot happen: the
	// database refuses them.
	SameName int
}

// catalogIssues lists what is wrong with one product, blocking first.
func catalogIssues(c catalogCheck) []catalogIssue {
	product := fmt.Sprintf("/products/%d", c.ID)
	var blocking, warn []catalogIssue
	if c.PriceCents <= 0 {
		blocking = append(blocking, catalogIssue{true, "No online price. Customers can't order it.", fmt.Sprintf("#price-%d", c.ID), "Set a price"})
	}
	if c.SameName > 0 {
		warn = append(warn, catalogIssue{false, fmt.Sprintf("%d other product%s share this name, so customers may not tell them apart.", c.SameName, pluralS(c.SameName)), product, "Rename it"})
	}
	if c.Stock <= 0 {
		warn = append(warn, catalogIssue{false, "Out of stock. Customers can see it but can't have it.", product, "Update stock"})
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
