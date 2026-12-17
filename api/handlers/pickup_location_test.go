package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// #896: the pickup card always tells a customer where to collect an order,
// and a store without a public address says so and gives its public
// contact details instead of an empty space.
func TestPickupLocationCard(t *testing.T) {
	render := func(p domain.PickupDetails) string {
		t.Helper()
		var b bytes.Buffer
		if err := commercePages.ExecuteTemplate(&b, "pickup_location", p); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}

	full := render(domain.PickupDetails{StoreName: "Corner Shop", Address: "12 Main St", Phone: "555-0100",
		ContactEmail: "hello@corner.example", Instructions: "Ring the bell"})
	for _, want := range []string{"Pickup details", "12 Main St", "Get directions", "Ring the bell", "Call 555-0100"} {
		if !strings.Contains(full, want) {
			t.Errorf("with an address: missing %q in %s", want, full)
		}
	}
	if strings.Contains(full, "data-pickup-address-missing") || strings.Contains(full, "mailto:") {
		t.Errorf("with an address: should not show the missing-address note or email: %s", full)
	}

	missing := render(domain.PickupDetails{StoreName: "Picayune <G> Mart", ContactEmail: "owner@shop.example"})
	for _, want := range []string{"Pickup details", "data-pickup-address-missing", "Pick up from Picayune &lt;G&gt; Mart",
		"hasn’t posted its pickup address online yet", "check with them", `href="mailto:owner@shop.example"`} {
		if !strings.Contains(missing, want) {
			t.Errorf("without an address: missing %q in %s", want, missing)
		}
	}
	if strings.Contains(missing, "Get directions") {
		t.Errorf("without an address: no directions link expected: %s", missing)
	}

	bare := render(domain.PickupDetails{})
	if !strings.Contains(bare, "Pick up from the store.") || strings.Contains(bare, "check with them") {
		t.Errorf("no details at all: want a plain note, got %s", bare)
	}
}
