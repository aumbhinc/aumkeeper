package services

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// The tax name and number are printed on invoice PDFs, whose built-in fonts
// hold Latin letters only, so both are kept to plain ones.
var (
	taxNamePattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 .,&()/'-]{0,29}$`)
	taxNumberPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ./-]{0,39}$`)
)

// FinanceStore keeps the settings and their history
// (repository.FinanceRepository, which documents the errors).
type FinanceStore interface {
	Get(ctx context.Context, workspaceID int) (domain.FinanceSettings, error)
	Save(ctx context.Context, workspaceID, userID int, next domain.FinanceSettings) error
	Admins(ctx context.Context, workspaceID int) ([]domain.Member, error)
	SetAccess(ctx context.Context, workspaceID, ownerID, adminID int, allow bool) error
	History(ctx context.Context, workspaceID, limit int) ([]domain.FinanceChange, error)
	TaxCategories(ctx context.Context, workspaceID int) ([]domain.TaxCategory, error)
	SaveTaxCategory(ctx context.Context, workspaceID, userID int, was string, next domain.TaxCategory) error
}

var _ FinanceStore = (*repository.FinanceRepository)(nil)

// FinanceService reads and changes a business's financial settings (#1535).
type FinanceService struct{ FinanceStore }

func NewFinanceService(store FinanceStore) *FinanceService { return &FinanceService{store} }

// FinanceInput is the settings form as typed.
type FinanceInput struct {
	Registration, Name, Number, Rate string
	Inclusive, NoTaxReduces          bool
	PurchaseTax                      string // "" from a page that doesn't ask
	YearMonth, YearDay               string
	Version                          string // of the settings the page showed
}

// InputFrom fills the form from the settings as saved.
func InputFrom(s domain.FinanceSettings) FinanceInput {
	in := FinanceInput{Registration: s.Registration, Name: s.Tax().Label(), Number: s.Number, Inclusive: s.Inclusive, NoTaxReduces: s.NoTaxReduces, PurchaseTax: s.PurchaseTax,
		YearMonth: strconv.Itoa(s.YearMonth), YearDay: strconv.Itoa(s.YearDay), Version: strconv.Itoa(s.Version)}
	if s.Rate > 0 {
		in.Rate = domain.FormatRate(s.Rate)
	}
	return in
}

// ApplyFinanceInput is now with what was typed, unsaved. Problems come back
// as ValidationErrors for "rate", "name", "number", "registration",
// "purchase_tax" and "year". A blank rate means no tax: a country's usual rate is never filled
// in here. What the form doesn't ask is left as it is.
func ApplyFinanceInput(now domain.FinanceSettings, in FinanceInput) (domain.FinanceSettings, error) {
	next, errs := now, ValidationErrors{}
	next.Version = -1 // an unreadable version matches nothing
	if v, err := strconv.Atoi(in.Version); err == nil && v >= 0 {
		next.Version = v
	}
	next.Inclusive, next.NoTaxReduces = in.Inclusive, in.NoTaxReduces
	switch in.Registration {
	case domain.RegistrationUnset, domain.Registered, domain.NotRegistered:
		next.Registration = in.Registration
	default:
		errs["registration"] = "Choose one of the answers."
	}
	switch in.PurchaseTax {
	case "": // a page from before this was asked
	case domain.PurchaseTaxUnset, domain.PurchaseTaxRecoverable, domain.PurchaseTaxInCost:
		next.PurchaseTax = in.PurchaseTax
	default:
		errs["purchase_tax"] = "Choose one of the answers."
	}
	usual := domain.FinanceSettings{Country: now.Country}.Tax().Label()
	next.Name, next.Number = strings.Join(strings.Fields(in.Name), " "), strings.Join(strings.Fields(in.Number), " ")
	if next.Name != "" && !taxNamePattern.MatchString(next.Name) {
		errs["name"] = fmt.Sprintf("Use up to 30 plain letters, such as %s.", usual)
	}
	if next.Name == usual {
		next.Name = "" // follow the usual name
	}
	if next.Number != "" && !taxNumberPattern.MatchString(next.Number) {
		errs["number"] = "Use up to 40 letters, digits, spaces, dots, dashes or slashes."
	}
	rate, _, err := ParseSalesTaxRate(in.Rate)
	if err != nil {
		errs["rate"] = fmt.Sprintf("Enter a rate from 0 to %d, or leave it blank for no tax.", domain.MaxSalesTaxRate)
	}
	next.Rate = math.Round(rate*1000) / 1000
	month, err1 := strconv.Atoi(strings.TrimSpace(in.YearMonth))
	day, err2 := strconv.Atoi(strings.TrimSpace(in.YearDay))
	if err1 != nil || err2 != nil || !domain.ValidYearStart(month, day) {
		errs["year"] = "Choose a month and a day it has every year."
	} else {
		next.YearMonth, next.YearDay = month, day
	}
	if len(errs) > 0 {
		return next, errs
	}
	return next, nil
}
