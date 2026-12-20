package handlers

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// The AI spending page (#1093) shows each business's cost against its plan
// revenue, flags a paying business over the threshold, escapes names, and
// says when a model was costed at the fallback price.
func TestAIEconomicsPage(t *testing.T) {
	e := domain.AIEconomics{
		MonthStart: time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC),
		Businesses: []domain.AIBusinessCost{
			{Name: "<b>Hot</b> Deli", Plan: "standard", Calls: 40, Millicents: 1_500_000, RevenueCents: 6900},
			{Name: "Corner Shop", Plan: "standard", Calls: 2, Millicents: 2_000, RevenueCents: 6900},
			{Name: "Free Café", Calls: 3, Millicents: 1_001},
		},
		Features:         []domain.AIFeatureCost{{Feature: "aum", Calls: 45, Millicents: 1_503_001, Repeats: 4}},
		Models:           []domain.AIModelCost{{Model: "known-model", Calls: 40, Millicents: 1_500_000}, {Model: "new-model", Calls: 5, Millicents: 3_001}},
		PublicCalls:      1,
		PublicMillicents: 10,
		RevenueCents:     13800,
		PayingBusinesses: 2,
	}
	page := aiEconomicsPage(e, func(m string) bool { return m == "known-model" })
	for _, want := range []string{
		"AI spending, December 2026",
		"<dt>AI cost so far</dt><dd>$15.04</dd>",
		"<dt>Plan revenue this month (2 paying)</dt><dd>$138.00</dd>",
		"<dt>Revenue left after AI</dt><dd>$122.96</dd>",
		"<dt>AI not covered by a paid plan</dt><dd>$0.02 ",
		"&lt;b&gt;Hot&lt;/b&gt; Deli</td><td>Intelligent</td><td>40</td><td>$15.00</td><td>$69.00</td><td><strong class=\"flag\">21.74%</strong>",
		"Corner Shop</td><td>Intelligent</td><td>2</td><td>$0.02</td><td>$69.00</td><td>0.03%</td>",
		"Free Café</td><td>Pays nothing</td><td>3</td><td>$0.02</td><td>$0.00</td><td>—</td>",
		"Public website helper</td><td>No business</td><td>1</td><td>$0.01</td>",
		"<td>aum</td><td>45</td><td>$15.04</td><td>$0.335</td><td>4</td>",
		"Priced at the fallback rate:</strong> new-model.",
		"<td>known-model</td><td>40</td><td>$15.00</td><td>configured</td>",
		"<td>new-model</td><td>5</td><td>$0.04</td><td>fallback</td>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "<b>Hot</b>") {
		t.Error("a business name was not escaped")
	}

	empty := aiEconomicsPage(domain.AIEconomics{MonthStart: e.MonthStart}, nil)
	if !strings.Contains(empty, "No AI calls this month.") || strings.Contains(empty, "fallback rate") || !strings.Contains(empty, "<dt>Revenue left after AI</dt><dd>$0.00</dd>") {
		t.Errorf("empty month page wrong:\n%s", empty)
	}
	if got := usd(-1234); got != "-$12.34" {
		t.Errorf("usd(-1234) = %q", got)
	}
}
