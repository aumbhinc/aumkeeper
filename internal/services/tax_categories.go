package services

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"aumkeeper/internal/domain"
)

// ParseTaxCategory reads a tax category as an owner typed it (#1536).
// Problems come back as ValidationErrors for "name", "kind" and "rate".
func ParseTaxCategory(id int, name, kind, rate string) (domain.TaxCategory, error) {
	c, errs := domain.TaxCategory{ID: id, Name: strings.Join(strings.Fields(name), " "), Kind: kind, Active: true}, ValidationErrors{}
	switch {
	case c.Name == "":
		errs["name"] = "Enter a name, such as Reduced."
	case utf8.RuneCountInString(c.Name) > 40 || strings.ContainsFunc(c.Name, func(r rune) bool { return !unicode.IsPrint(r) }):
		errs["name"] = "Use up to 40 letters, digits and spaces."
	}
	switch {
	case !slices.Contains(domain.TaxKinds, kind):
		errs["kind"] = "Choose how these products are taxed."
	case kind == domain.TaxTaxable:
		v, _, err := ParseSalesTaxRate(rate)
		if c.Rate = math.Round(v*1000) / 1000; err != nil || c.Rate <= 0 {
			errs["rate"] = fmt.Sprintf("Enter a rate above 0, up to %d. For no tax, choose zero-rated or exempt.", domain.MaxSalesTaxRate)
		}
	}
	if len(errs) > 0 {
		return c, errs
	}
	return c, nil
}
