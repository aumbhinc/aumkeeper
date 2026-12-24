package services

import (
	"regexp"
	"testing"
)

func TestGeneratedSKUIsShortAndReadable(t *testing.T) {
	shape := regexp.MustCompile(`^SKU-[2-9BCDFGHJKMNP-TV-Z]{8}$`)
	seen := map[string]bool{}
	for range 20_000 {
		sku := generateSKU()
		if !shape.MatchString(sku) {
			t.Fatalf("generated %q", sku)
		}
		if seen[sku] {
			t.Fatalf("%q generated twice in %d", sku, len(seen))
		}
		seen[sku] = true
	}
	for _, n := range []uint64{0, 1, 1<<64 - 1} {
		if sku := shortSKU(n); !shape.MatchString(sku) {
			t.Fatalf("shortSKU(%d) = %q", n, sku)
		}
	}
}
