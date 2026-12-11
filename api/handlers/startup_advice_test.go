package handlers

import (
	"strings"
	"testing"
)

func TestStartupAdvice(t *testing.T) {
	market, pricing, licensing, readiness := startupAdvice("food", -100, -500)
	if !strings.Contains(market, "menu") || !strings.Contains(pricing, "ingredient") || !strings.Contains(licensing, "food safety") {
		t.Fatal("missing industry guidance")
	}
	if !strings.Contains(readiness, "not positive") || !strings.Contains(readiness, "does not cover") {
		t.Fatal("missing financial risk warnings")
	}
	if validStartupIndustry("unknown") || !validStartupIndustry("") {
		t.Fatal("incorrect industry validation")
	}
}
