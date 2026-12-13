package handlers

import (
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

func TestPublicFactsComeFromThePages(t *testing.T) {
	facts := PublicFacts("help@example.test")
	for _, want := range []string{"Zelle", "/features/orders", "/for/convenience-stores", "help@example.test", "Profit margin calculator"} {
		if !strings.Contains(facts, want) {
			t.Fatalf("facts missing %q", want)
		}
	}
	if domain.EarlyAccess && !strings.Contains(facts, "free during early access") {
		t.Fatal("facts don't say it is free during early access")
	}
	pages := PublicPages()
	for _, p := range []string{"/help", "/#pricing", "/features/staff", "/for/liquor-stores"} {
		if pages[p] == "" {
			t.Fatalf("no label for %s", p)
		}
	}
}
