package handlers

import (
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// After a stale save, what was submitted is compared with the latest version
// field by field, as each form labels and shows them (#1545). Only fields
// the person's form can change are listed. Submitted records must already be
// normalized. The staff form has no Social Security number.

func customerDifferences(mine, latest domain.Customer, local currency.Local, canPrice bool) []render.TypedValue {
	fields := func(c domain.Customer) []render.TypedValue {
		status := "Active"
		if c.Status == domain.CustomerInactive {
			status = "Inactive"
		}
		out := []render.TypedValue{
			{Label: "First name", Value: c.FirstName},
			{Label: "Last name", Value: c.LastName},
			{Label: "Company", Value: c.Company},
			{Label: "Email address", Value: c.Email},
			{Label: "Phone number", Value: c.PhoneNumber},
			{Label: "Street address", Value: c.Street},
			{Label: "City", Value: c.City},
			{Label: local.RegionName, Value: c.State},
			{Label: local.PostalName, Value: c.ZipCode},
			{Label: "Status", Value: status},
			{Label: "Internal notes", Value: c.Notes},
		}
		if canPrice {
			level := "Retail prices"
			if c.PriceLevel == domain.PriceLevelWholesale {
				level = "Wholesale prices"
			}
			out = append(out, render.TypedValue{Label: "Price level", Value: level})
		}
		return out
	}
	return differences(fields(mine), fields(latest))
}

func staffDifferences(mine, latest domain.Staff, canPay bool) []render.TypedValue {
	// The form leaves the frequency blank when there is no wage (see
	// formDataFrom), so a blank one has not changed it.
	if latest.Wage == 0 && mine.PaymentFrequency == "" {
		latest.PaymentFrequency = ""
	}
	fields := func(s domain.Staff) []render.TypedValue {
		status := "Active"
		if s.Status == services.StaffInactive {
			status = "Inactive"
		}
		out := []render.TypedValue{
			{Label: "First name", Value: s.FirstName},
			{Label: "Last name", Value: s.LastName},
			{Label: "Job role", Value: s.Role},
			{Label: "Phone number", Value: s.PhoneNumber},
			{Label: "Email", Value: s.Email},
			{Label: "Middle name", Value: s.MiddleName},
			{Label: "Street address", Value: s.Street},
			{Label: "City", Value: s.City},
			{Label: "State", Value: s.State},
			{Label: "ZIP code", Value: s.ZipCode},
			{Label: "Status", Value: status},
			{Label: "Internal notes", Value: s.Comments},
		}
		if canPay {
			frequency := s.PaymentFrequency
			for _, f := range services.PaymentFrequencies {
				if f.Value == frequency {
					frequency = f.Label
				}
			}
			out = append(out,
				render.TypedValue{Label: "Dependents claimed", Value: strconv.Itoa(s.DependentClaims)},
				render.TypedValue{Label: "Wage / salary", Value: strconv.FormatFloat(s.Wage, 'f', 2, 64)},
				render.TypedValue{Label: "Payment frequency", Value: frequency})
		}
		return out
	}
	return differences(fields(mine), fields(latest))
}

// differences returns the entries of mine whose values are not latest's.
// Both list the same fields in the same order.
func differences(mine, latest []render.TypedValue) []render.TypedValue {
	// A browser sends every line break as CR LF, however it was saved.
	lines := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
	var out []render.TypedValue
	for i, f := range mine {
		if lines(f.Value) != lines(latest[i].Value) {
			if f.Value == "" {
				f.Value = "(blank)"
			}
			out = append(out, f)
		}
	}
	return out
}
