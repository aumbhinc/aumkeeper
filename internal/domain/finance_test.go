package domain

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func codes(fs []Finding) (out []string) {
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

func TestFinanceFindings(t *testing.T) {
	at := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	make := func(country string, edit func(*FinanceSettings)) FinanceSettings {
		s := DefaultFinanceSettings()
		s.Country, s.ConfirmedAt = country, &at
		if edit != nil {
			edit(&s)
		}
		return s
	}
	nepal := []string{"year_confirm", "country_rules"}
	for _, tc := range []struct {
		name string
		s    FinanceSettings
		want []string
	}{
		{"US, confirmed, as most are", make("US", func(s *FinanceSettings) { s.Rate = 8.25 }), nil},
		{"US, nothing confirmed", make("US", func(s *FinanceSettings) { s.ConfirmedAt = nil }), []string{"never_confirmed"}},
		{"rate, not registered", make("US", func(s *FinanceSettings) { s.Rate, s.Registration = 8, NotRegistered }), []string{"rate_not_registered"}},
		{"registered, no number or rate", make("US", func(s *FinanceSettings) { s.Registration = Registered }), []string{"registered_no_number", "registered_no_rate"}},
		{"registered and complete", make("US", func(s *FinanceSettings) { s.Registration, s.Number, s.Rate = Registered, "1", 8 }), nil},
		{"inclusive with no rate", make("US", func(s *FinanceSettings) { s.Inclusive = true }), []string{"inclusive_no_rate"}},
		{"price drops with no tax", make("US", func(s *FinanceSettings) { s.Inclusive, s.NoTaxReduces, s.Rate = true, true, 8 }), []string{"no_tax_reduces"}},
		{"Nepal, unregistered", make("NP", nil), nepal},
		{"Nepal, standard rate, registered", make("NP", func(s *FinanceSettings) { s.Rate, s.Registration, s.Number = 13, Registered, "3" }), nepal},
		{"Nepal, rate but not said", make("NP", func(s *FinanceSettings) { s.Rate = 13 }), append([]string{"registration_unknown"}, nepal...)},
		{"Nepal, another rate", make("NP", func(s *FinanceSettings) { s.Rate, s.Registration, s.Number = 5, Registered, "3" }), append([]string{"rate_unusual"}, nepal...)},
		{"claims back, registered", make("US", func(s *FinanceSettings) {
			s.Rate, s.Number, s.Registration, s.PurchaseTax = 8, "1", Registered, PurchaseTaxRecoverable
		}), []string{"purchase_tax_mixed"}},
		{"claims back, not registered", make("US", func(s *FinanceSettings) { s.Registration, s.PurchaseTax = NotRegistered, PurchaseTaxRecoverable }), []string{"recoverable_not_registered", "purchase_tax_mixed"}},
		{"claims back, not said", make("NP", func(s *FinanceSettings) { s.PurchaseTax = PurchaseTaxRecoverable }), append([]string{"recoverable_registration_unknown", "purchase_tax_mixed"}, nepal...)},
		{"can't claim, not registered", make("NP", func(s *FinanceSettings) { s.Registration, s.PurchaseTax = NotRegistered, PurchaseTaxInCost }), nepal},
		{"can't claim, registered", make("US", func(s *FinanceSettings) {
			s.Rate, s.Number, s.Registration, s.PurchaseTax = 8, "1", Registered, PurchaseTaxInCost
		}), []string{"purchase_tax_registered"}},
		{"a country not registered here", make("FR", func(s *FinanceSettings) { s.Rate = 20 }), nil},
	} {
		if got := codes(tc.s.Findings()); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, f := range make("NP", func(s *FinanceSettings) { s.Rate = 5 }).Findings() {
		if f.Code == "rate_unusual" && (f.Severity != SeverityInfo || !strings.HasSuffix(f.Text, "?")) {
			t.Errorf("another rate is a question, not a mistake: %+v", f)
		}
		for _, claim := range []string{"compliant", "threshold", "turnover"} {
			if strings.Contains(f.Text, claim) {
				t.Errorf("%s claims too much: %q", f.Code, f.Text)
			}
		}
	}
}

func TestFinanceChangeFindings(t *testing.T) {
	was := DefaultFinanceSettings()
	was.Rate, was.SellsOnline = 13, true
	now := was
	if got := now.ChangeFindings(was); got != nil {
		t.Errorf("no change: %v", got)
	}
	now.Inclusive = true
	if got := now.ChangeFindings(was); len(got) != 1 || !strings.Contains(got[0].Text, "prices shown there stay the same") {
		t.Errorf("online store: %v", got)
	}
	was.SellsOnline, now.SellsOnline = false, false
	if got := now.ChangeFindings(was); got != nil {
		t.Errorf("no store: %v", got)
	}
	was = now
	for treatment, want := range map[string]string{PurchaseTaxRecoverable: "without tax", PurchaseTaxInCost: "with tax included", PurchaseTaxUnset: "won't ask for tax"} {
		was.PurchaseTax, now.PurchaseTax = "before", treatment
		was.Name, now.Name = "Tax", "Tax"
		if got := now.ChangeFindings(was); !slices.Equal(codes(got), []string{"purchase_tax_new", "purchase_tax_old"}) || !strings.Contains(got[0].Text, want) {
			t.Errorf("%s: %v", treatment, got)
		}
	}
}

func TestSameCharges(t *testing.T) {
	added, inside := SaleTax{Rate: 13}, SaleTax{Rate: 13, Inclusive: true}
	reduce := func(t SaleTax) SaleTax { t.NoTaxReduces = true; return t }
	for _, tc := range []struct {
		a, b SaleTax
		same bool
	}{
		{added, added, true}, {added, inside, false}, {added, SaleTax{Rate: 5}, false},
		{added, reduce(added), true}, // means nothing when tax is added
		{inside, reduce(inside), false},
		{SaleTax{}, SaleTax{Inclusive: true, NoTaxReduces: true}, true}, // no rate, no tax
	} {
		if got := tc.a.SameCharges(tc.b); got != tc.same || tc.b.SameCharges(tc.a) != tc.same {
			t.Errorf("%+v and %+v: %v", tc.a, tc.b, got)
		}
	}
}

func TestExemptSale(t *testing.T) {
	lines := []PriceLine{{UnitCents: 11300, Quantity: 1}}
	for _, tc := range []struct {
		tax                 SaleTax
		total, tax2, remove int64
	}{
		{SaleTax{Rate: 13, Inclusive: true, Exempt: true}, 11300, 0, 0},
		{SaleTax{Rate: 13, Inclusive: true, Exempt: true, NoTaxReduces: true}, 10000, 0, 1300},
		{SaleTax{Rate: 13, Exempt: true, NoTaxReduces: true}, 11300, 0, 0},
		{SaleTax{Rate: 13, NoTaxReduces: true}, 12769, 1469, 0},
		{SaleTax{Rate: 13, Inclusive: true, NoTaxReduces: true}, 11300, 1300, 0},
	} {
		_, got, err := PriceSale(lines, Discount{}, tc.tax)
		if err != nil || got.Total != tc.total || got.Tax != tc.tax2 || got.TaxRemoved != tc.remove {
			t.Errorf("%+v: %+v %v", tc.tax, got, err)
		}
	}
}

func TestFinancialYear(t *testing.T) {
	day := func(s string) time.Time { d, _ := time.Parse(time.DateOnly, s); return d }
	for _, tc := range []struct {
		month, d        int
		on, first, last string
	}{
		{1, 1, "2026-12-24", "2026-01-01", "2026-12-31"},
		{7, 17, "2026-12-24", "2026-07-17", "2027-07-16"},
		{7, 17, "2026-07-16", "2025-07-17", "2026-07-16"},
		{7, 17, "2026-07-17", "2026-07-17", "2027-07-16"},
	} {
		from, to := FinanceSettings{YearMonth: tc.month, YearDay: tc.d}.YearOf(day(tc.on))
		if !from.Equal(day(tc.first)) || !to.Equal(day(tc.last)) {
			t.Errorf("%+v: %s to %s", tc, from, to)
		}
	}
	for _, bad := range [][2]int{{0, 1}, {13, 1}, {2, 29}, {4, 31}, {1, 0}, {1, 32}} {
		if ValidYearStart(bad[0], bad[1]) {
			t.Errorf("%v accepted", bad)
		}
	}
}
