package services

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// The tax name and number are printed on invoice PDFs, whose built-in fonts
// hold Latin letters only, so both are kept to plain ones.
var (
	taxNamePattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 .,&()/'-]{0,29}$`)
	taxNumberPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ./-]{0,39}$`)
)

// TaxSettingsInput is the tax settings form as typed.
type TaxSettingsInput struct {
	Name, Number, Rate string
	Inclusive          bool // prices already include the tax
}

// SaveTaxSettings checks and saves how a business in country charges and
// prints its tax (#1339). Only an owner can: anyone else gets
// repository.ErrNotFound. Problems come back as ValidationErrors for "name",
// "number" and "rate". A blank rate means no tax; the country's standard
// rate is never filled in here.
func (s *OrderService) SaveTaxSettings(ctx context.Context, workspaceID, userID int, country string, in TaxSettingsInput) (domain.TaxSettings, error) {
	if workspaceID <= 0 {
		return domain.TaxSettings{}, ErrNoWorkspace
	}
	usual := currency.TaxFor(country, "", "")
	out := domain.TaxSettings{Name: strings.Join(strings.Fields(in.Name), " "), Number: strings.Join(strings.Fields(in.Number), " ")}
	errs := ValidationErrors{}
	if out.Name != "" && !taxNamePattern.MatchString(out.Name) {
		errs["name"] = fmt.Sprintf("Use up to 30 plain letters, such as %s.", usual.Label())
	}
	if out.Name == usual.Label() {
		out.Name = "" // follow the usual name
	}
	if out.Number != "" && !taxNumberPattern.MatchString(out.Number) {
		errs["number"] = "Use up to 40 letters, digits, spaces, dots, dashes or slashes."
	}
	out.Inclusive = in.Inclusive
	rate, _, err := ParseSalesTaxRate(in.Rate)
	if err != nil {
		errs["rate"] = fmt.Sprintf("Enter a rate from 0 to %d, or leave it blank for no tax.", domain.MaxSalesTaxRate)
	}
	out.Rate = math.Round(rate*1000) / 1000
	if len(errs) > 0 {
		return out, errs
	}
	return out, s.repo.SaveTaxSettings(ctx, workspaceID, userID, out)
}
