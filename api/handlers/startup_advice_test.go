package handlers

import (
	"strings"
	"testing"
)

func TestStartupAdvice(t *testing.T) {
	market, pricing, licensing, readiness := startupAdvice("food", -100, -500)
	if !strings.Contains(market.Text, "menu") || !strings.Contains(pricing.Text, "ingredient") || !strings.Contains(licensing.Text, "food safety") {
		t.Fatal("missing industry guidance")
	}
	if !strings.Contains(readiness.Text, "not positive") || !strings.Contains(readiness.Text, "does not cover") {
		t.Fatal("missing financial risk warnings")
	}
	if validStartupIndustry("unknown") || !validStartupIndustry("") {
		t.Fatal("incorrect industry validation")
	}
}
