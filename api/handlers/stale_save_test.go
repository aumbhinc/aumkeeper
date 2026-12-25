package handlers

import (
	"reflect"
	"testing"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// Someone who can't see pay or choose price levels has not changed them, so
// they neither stop a double tap from matching nor appear in the list.
func TestStaleSaveComparesOnlyWhatTheFormCanChange(t *testing.T) {
	local := currency.LocalFor("US")
	mine := domain.Customer{Company: "Corner Cafe", Status: domain.CustomerActive, PriceLevel: domain.PriceLevelRetail}
	latest := mine
	latest.PriceLevel = domain.PriceLevelWholesale
	if got := customerDifferences(mine, latest, local, false); len(got) != 0 {
		t.Errorf("customer, no price level: %v", got)
	}
	if got := customerDifferences(mine, latest, local, true); len(got) != 1 {
		t.Errorf("customer, price level: %v", got)
	}

	me := domain.Staff{FirstName: "Jane", Status: "active"}
	now := me
	now.Wage, now.PaymentFrequency = 21, "hourly"
	if got := staffDifferences(me, now, false); len(got) != 0 {
		t.Errorf("staff, no pay: %v", got)
	}
	want := []render.TypedValue{{Label: "Wage / salary", Value: "0.00"}, {Label: "Payment frequency", Value: "(blank)"}}
	if got := staffDifferences(me, now, true); !reflect.DeepEqual(got, want) {
		t.Errorf("staff, pay: %v, want %v", got, want)
	}
	// An old record with a frequency and no wage shows it blank in the form.
	now.Wage = 0
	if got := staffDifferences(me, now, true); len(got) != 0 {
		t.Errorf("staff, frequency without a wage: %v", got)
	}
}
