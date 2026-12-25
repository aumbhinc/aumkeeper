package domain

import (
	"fmt"
	"strconv"
	"time"

	"aumkeeper/internal/currency"
)

// This file is the configuration engine behind Business settings (#1535):
// the settings as one value, the checks on them, and worked examples. It
// reads nothing and saves nothing. Whatever differs by country comes from
// the country's profile in internal/currency, so nothing here names one.

// How a business stands with the tax office.
const (
	RegistrationUnset = "unset"
	Registered        = "registered"
	NotRegistered     = "not_registered"
)

// How the tax a supplier charges is treated (#1538). A bill keeps the one it
// was recorded under.
const (
	PurchaseTaxUnset       = "unset"       // bills don't record tax: the total is the cost
	PurchaseTaxRecoverable = "recoverable" // claimed back: its own account, never cost
	PurchaseTaxInCost      = "in_cost"     // not claimed back: part of the cost
)

// RecoverableTax is the part of a bill's tax that is not cost.
func RecoverableTax(treatment string, taxCents int64) int64 {
	if treatment == PurchaseTaxRecoverable {
		return taxCents
	}
	return 0
}

// FinanceSettings is everything an owner decides about how the business
// charges tax and keeps its year. The zero value, read through
// DefaultFinanceSettings, is a business that has chosen nothing.
type FinanceSettings struct {
	Country, Currency, TimeZone string // shown here, changed elsewhere

	TaxSettings         // name, number, rate, inclusive and what "no tax" does
	Registration string // RegistrationUnset, Registered or NotRegistered
	// PurchaseTax is how the tax on new supplier bills is treated (#1538):
	// PurchaseTaxUnset, PurchaseTaxRecoverable or PurchaseTaxInCost.
	PurchaseTax string
	// YearMonth and YearDay are the first day of the financial year.
	YearMonth, YearDay int

	// SellsOnline is whether the online store is open: a fact, not a setting.
	SellsOnline bool

	// Version goes up with every change; a page showing an older one can't
	// save. ConfirmedAt is nil until someone confirms the settings as they
	// stand.
	Version     int
	ConfirmedAt *time.Time
	ConfirmedBy string
}

// DefaultFinanceSettings is what a business has before it chooses anything.
func DefaultFinanceSettings() FinanceSettings {
	return FinanceSettings{Registration: RegistrationUnset, PurchaseTax: PurchaseTaxUnset, YearMonth: 1, YearDay: 1}
}

// Tax is the tax as the business and its country name it.
func (s FinanceSettings) Tax() currency.Tax { return currency.TaxFor(s.Country, s.Name, s.Number) }

// profile is what is known about the country; the zero value, which
// suggests nothing, for one that isn't registered.
func (s FinanceSettings) profile() currency.Country {
	c, _ := currency.LookupCountry(s.Country)
	return c
}

// YearStart writes the first day of the financial year: "July 17".
func (s FinanceSettings) YearStart() string {
	return time.Month(s.YearMonth).String() + " " + strconv.Itoa(s.YearDay)
}

// YearOf is the first and last day of the financial year that day is in.
func (s FinanceSettings) YearOf(day time.Time) (from, to time.Time) {
	from = time.Date(day.Year(), time.Month(s.YearMonth), s.YearDay, 0, 0, 0, 0, time.UTC)
	if today := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC); today.Before(from) {
		from = from.AddDate(-1, 0, 0)
	}
	return from, from.AddDate(1, 0, -1)
}

// ValidYearStart reports whether a financial year can start on that day
// every year.
func ValidYearStart(month, day int) bool {
	if month < 1 || month > 12 || day < 1 {
		return false
	}
	return time.Date(2001, time.Month(month), day, 0, 0, 0, 0, time.UTC).Month() == time.Month(month)
}

// Severity of a finding.
type Severity string

const (
	SeverityInfo Severity = "info" // worth knowing
	SeverityWarn Severity = "warn" // probably a mistake
	// SeverityAccountant is for what AumKeeper can't judge: the owner should
	// ask an accountant.
	SeverityAccountant Severity = "accountant"
)

// Finding is one thing to look at in the settings, in plain words. Code is
// stable; Field names the part of the page it is about.
type Finding struct {
	Code     string
	Severity Severity
	Field    string
	Text     string
}

// Findings checks the settings as they stand. The page, the accountant's
// summary and Aum all say these same things. A finding never blocks saving
// and never claims that settings are legally right.
func (s FinanceSettings) Findings() []Finding {
	var out []Finding
	add := func(code string, sev Severity, field, text string) {
		out = append(out, Finding{Code: code, Severity: sev, Field: field, Text: text})
	}
	tax, country := s.Tax(), s.profile()
	inline := tax.Inline()
	switch {
	case s.Rate > 0 && s.Registration == NotRegistered:
		add("rate_not_registered", SeverityWarn, "registration", fmt.Sprintf(
			"You charge %s%% %s, but say the business is not registered for it. Only charge %s if you are allowed to.", FormatRate(s.Rate), inline, inline))
	case s.Rate > 0 && s.Registration == RegistrationUnset && country.TaxByRegistration:
		add("registration_unknown", SeverityWarn, "registration", fmt.Sprintf(
			"You charge %s%% %s. Say whether the business is registered for it.", FormatRate(s.Rate), inline))
	}
	if s.Registration == Registered && s.Number == "" {
		add("registered_no_number", SeverityWarn, "number", fmt.Sprintf(
			"The business is registered for %s, but no registration number is entered, so none is printed on invoices.", inline))
	}
	if s.Registration == Registered && s.Rate <= 0 {
		add("registered_no_rate", SeverityWarn, "rate", fmt.Sprintf(
			"The business is registered for %s, but the rate is empty, so sales charge none. Is that right?", inline))
	}
	if usual := country.SuggestedTaxRate; usual > 0 && s.Rate > 0 && (s.Rate-usual >= 1 || usual-s.Rate >= 1) {
		add("rate_unusual", SeverityInfo, "rate", fmt.Sprintf(
			"Your rate is %s%%. The standard %s rate in %s is %s%%, though some supplies are taxed differently. Is %s%% the rate for what you sell?",
			FormatRate(s.Rate), inline, country.Name, FormatRate(usual), FormatRate(s.Rate)))
	}
	if s.Inclusive && s.Rate <= 0 {
		add("inclusive_no_rate", SeverityWarn, "inclusive", fmt.Sprintf(
			"Your prices are marked as including %s, but the rate is empty, so none is recorded on sales.", inline))
	}
	if s.Inclusive && s.NoTaxReduces && s.Rate > 0 {
		add("no_tax_reduces", SeverityAccountant, "no_tax", fmt.Sprintf(
			"A sale marked as having no %s costs the customer less. Ask your accountant when the law allows that.", inline))
	}
	switch {
	case s.PurchaseTax == PurchaseTaxRecoverable && s.Registration == NotRegistered:
		add("recoverable_not_registered", SeverityWarn, "purchase_tax", fmt.Sprintf(
			"You say you can claim back the %s on purchases, but also that the business is not registered for it. Usually only a registered business can.", inline))
	case s.PurchaseTax == PurchaseTaxRecoverable && s.Registration == RegistrationUnset:
		add("recoverable_registration_unknown", SeverityWarn, "purchase_tax", fmt.Sprintf(
			"You say you can claim back the %s on purchases. Say whether the business is registered for it: usually only a registered business can.", inline))
	}
	switch {
	case s.PurchaseTax == PurchaseTaxRecoverable:
		add("purchase_tax_mixed", SeverityAccountant, "purchase_tax", fmt.Sprintf(
			"AumKeeper counts all the %s you enter on a supplier bill as claimable. Confirm that with your accountant, above all if you sell anything exempt or if only part of it can be claimed: AumKeeper doesn't split it.", inline))
	case s.PurchaseTax == PurchaseTaxInCost && s.Registration == Registered:
		add("purchase_tax_registered", SeverityAccountant, "purchase_tax", fmt.Sprintf(
			"The business is registered for %s, but the %s on its purchases counts as a cost. Ask your accountant whether you can claim it back.", inline, inline))
	}
	if country.YearMonth > 0 && (country.YearMonth != 1 || country.YearDay != 1) {
		// A year other than the calendar's is worth confirming either way.
		text := country.YearNote
		if s.YearMonth != country.YearMonth || s.YearDay != country.YearDay {
			text = fmt.Sprintf("Your financial year is set to start on %s. ", s.YearStart()) + text
		}
		add("year_confirm", SeverityAccountant, "year", text)
	}
	if country.AccountantNote != "" {
		add("country_rules", SeverityAccountant, "", country.AccountantNote)
	}
	if s.ConfirmedAt == nil {
		add("never_confirmed", SeverityInfo, "", "Nobody has confirmed these settings as they are now. Check them, then save to confirm.")
	}
	return out
}

// FormatRate writes a rate the way owners type it: "8.25", "13".
func FormatRate(rate float64) string { return strconv.FormatFloat(rate, 'f', -1, 64) }

// SameCharges reports whether every sale would cost and record the same
// under both: what the change confirmation asks.
func (t SaleTax) SameCharges(u SaleTax) bool {
	if t.Rate <= 0 && u.Rate <= 0 {
		return true
	}
	return t.Rate == u.Rate && t.Inclusive == u.Inclusive && (!t.Inclusive || t.NoTaxReduces == u.NoTaxReduces)
}

// ExampleCents is the price in the worked examples: 100.00.
const ExampleCents = 10000

// SaleExample is one worked sale of an item priced ExampleCents. Kind is
// "plain", "discount" (10% off) or "no_tax".
type SaleExample struct {
	Kind   string
	Totals SaleTotals
}

// SaleExamples prices the examples exactly as a real sale is priced.
func SaleExamples(t SaleTax) []SaleExample {
	price := func(kind string, d Discount, t SaleTax) SaleExample {
		_, totals, err := PriceSale([]PriceLine{{UnitCents: ExampleCents, Quantity: 1}}, d, t)
		if err != nil {
			panic(err) // a fixed sale; only an impossible discount fails
		}
		return SaleExample{Kind: kind, Totals: totals}
	}
	t.Exempt = false
	out := []SaleExample{price("plain", Discount{}, t), price("discount", Discount{Percent: 10}, t)}
	if t.Rate > 0 {
		t.Exempt = true
		out = append(out, price("no_tax", Discount{}, t))
	}
	return out
}

// ChangeFindings is what an owner should know before moving from was to s.
func (s FinanceSettings) ChangeFindings(was FinanceSettings) []Finding {
	inline := s.Tax().Inline()
	var out []Finding
	if s.PurchaseTax != was.PurchaseTax {
		add := func(code, text string) {
			out = append(out, Finding{Code: code, Severity: SeverityWarn, Field: "purchase_tax", Text: text})
		}
		switch s.PurchaseTax {
		case PurchaseTaxRecoverable:
			add("purchase_tax_new", fmt.Sprintf("On new supplier bills, the %s you enter goes to its own account and is not part of what your stock cost. From now on, enter costs on orders, deliveries and products without %s.", inline, inline))
		case PurchaseTaxInCost:
			add("purchase_tax_new", fmt.Sprintf("On new supplier bills, the %s is part of what your stock cost. From now on, enter costs on orders, deliveries and products with %s included.", inline, inline))
		default:
			add("purchase_tax_new", fmt.Sprintf("New supplier bills won't ask for %s. The whole bill is what your stock cost.", inline))
		}
		add("purchase_tax_old", "Bills already recorded stay as they are, and so do the costs of your products. Check any order you have started: its costs were entered before this change.")
	}
	if !s.SellsOnline || s.SaleTax.SameCharges(was.SaleTax) {
		return out
	}
	text := fmt.Sprintf("Your online store uses this too. The prices shown there stay the same, but the %s customers are charged at checkout changes.", inline)
	if s.Inclusive && !was.Inclusive {
		text = fmt.Sprintf("Your online store uses this too. The prices shown there stay the same, but from now on the %s is inside them instead of added at checkout.", inline)
	} else if s.Inclusive {
		text = fmt.Sprintf("Your online store uses this too. The prices shown there stay the same, but the %s inside them changes.", inline)
	}
	return append(out, Finding{Code: "online_prices", Severity: SeverityWarn, Field: "inclusive", Text: text})
}

// FinanceChange is one row of the settings' history. Old and New are kept
// as they were stored; FieldAllowedAdmin's name the person.
type FinanceChange struct {
	ID       int64
	At       time.Time
	Actor    string
	Role     string
	Field    string
	Old, New string
}

// The fields the history names. Later settings add their own.
const (
	FieldTaxName      = "tax_name"
	FieldTaxNumber    = "tax_number"
	FieldTaxRate      = "tax_rate"
	FieldInclusive    = "prices_include_tax"
	FieldNoTaxPrice   = "no_tax_price"
	FieldRegistration = "tax_registration"
	FieldPurchaseTax  = "purchase_tax"
	FieldYearStart    = "year_start"
	FieldAllowedAdmin = "allowed_admin"
	FieldTaxCategory  = "tax_category" // a TaxCategory in words (#1536)
	FieldConfirmed    = "confirmed"
	FieldCountry      = "country"
)

// Changes lists what differs from was to s, one entry a field, as the
// history stores it.
func (s FinanceSettings) Changes(was FinanceSettings) []FinanceChange {
	var out []FinanceChange
	add := func(field, from, to string) {
		if from != to {
			out = append(out, FinanceChange{Field: field, Old: from, New: to})
		}
	}
	yes := map[bool]string{true: "yes", false: "no"}
	noTax := map[bool]string{true: "reduce", false: "keep"}
	year := func(s FinanceSettings) string { return fmt.Sprintf("%02d-%02d", s.YearMonth, s.YearDay) }
	add(FieldRegistration, was.Registration, s.Registration)
	add(FieldTaxName, was.Name, s.Name)
	add(FieldTaxNumber, was.Number, s.Number)
	add(FieldTaxRate, FormatRate(was.Rate), FormatRate(s.Rate))
	add(FieldInclusive, yes[was.Inclusive], yes[s.Inclusive])
	add(FieldNoTaxPrice, noTax[was.NoTaxReduces], noTax[s.NoTaxReduces])
	add(FieldPurchaseTax, was.PurchaseTax, s.PurchaseTax)
	add(FieldYearStart, year(was), year(s))
	return out
}
