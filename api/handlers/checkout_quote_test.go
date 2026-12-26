package handlers

import (
	"strings"
	"testing"
	"time"
)

func TestCheckoutQuoteSecurity(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	now := time.Unix(1800000000, 0)
	q := checkoutQuote{WorkspaceID: 7, Slug: "test-store", Items: []cartQuantity{{ID: 1, Quantity: 2}}, Total: 1250, UnitPrices: []int64{600}, Tax: 50}
	signed, err := signCheckoutQuote(key, q, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := verifyCheckoutQuote(key, signed, 7, "test-store", now)
	if err != nil || got.Total != 1250 || got.Tax != 50 || len(got.UnitPrices) != 1 || got.UnitPrices[0] != 600 || len(got.Token) != 48 || len(got.Items) != 1 || got.Items[0].Quantity != 2 {
		t.Fatalf("unexpected quote: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		name      string
		key       []byte
		value     string
		workspace int
		slug      string
		at        time.Time
	}{
		{"wrong key", []byte(strings.Repeat("x", 32)), signed, 7, "test-store", now},
		{"wrong tenant", key, signed, 8, "test-store", now},
		{"wrong slug", key, signed, 7, "other-store", now},
		{"expired", key, signed, 7, "test-store", now.Add(15 * time.Minute)},
		{"tampered", key, "!" + signed, 7, "test-store", now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := verifyCheckoutQuote(tc.key, tc.value, tc.workspace, tc.slug, tc.at); err == nil {
				t.Fatal("invalid quote accepted")
			}
		})
	}
}

func TestCheckoutQuoteRejectsInconsistentPrices(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	q := checkoutQuote{WorkspaceID: 7, Slug: "test-store", Items: []cartQuantity{{ID: 1, Quantity: 2}}, Total: 1250, UnitPrices: []int64{599}, Tax: 50}
	if _, err := signCheckoutQuote(key, q, time.Now()); err == nil {
		t.Fatal("inconsistent quote accepted")
	}
}

// A quote whose prices hold the tax totals its prices, not its prices plus
// tax, and neither kind passes for the other (#1339).
func TestCheckoutQuoteWithTaxInside(t *testing.T) {
	key, now := []byte(strings.Repeat("k", 32)), time.Unix(1800000000, 0)
	q := checkoutQuote{WorkspaceID: 7, Slug: "test-store", Items: []cartQuantity{{ID: 1, Quantity: 1}}, Total: 11300, UnitPrices: []int64{11300}, Tax: 1300, TaxIncluded: true}
	signed, err := signCheckoutQuote(key, q, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := verifyCheckoutQuote(key, signed, 7, "test-store", now); err != nil || !got.TaxIncluded || got.Total != 11300 {
		t.Fatalf("quote read back: %+v %v", got, err)
	}
	q.TaxIncluded = false
	if _, err := signCheckoutQuote(key, q, now); err == nil {
		t.Error("tax inside the total was accepted as added tax")
	}
	q.Total, q.TaxIncluded = 12600, true
	if _, err := signCheckoutQuote(key, q, now); err == nil {
		t.Error("added tax was accepted as tax inside the total")
	}
}
