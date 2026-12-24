package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// The public plan profitability calculator (#625) opens with an example,
// compares the three plans from the owner's own figures, labels every
// result as an estimate, and refuses figures it can't use.
func TestPlanProfitPage(t *testing.T) {
	// As once paid plans are sold and Specialist is open; the gates as they
	// stand today are TestPlanProfitPageGates.
	ea, cs := domain.EarlyAccess, domain.SpecialistComingSoon
	domain.EarlyAccess, domain.SpecialistComingSoon = false, false
	t.Cleanup(func() { domain.EarlyAccess, domain.SpecialistComingSoon = ea, cs })
	h := NewPlanProfitHandler(featureRenderer(t))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tools/plan-profit-calculator", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET status = %d", w.Code)
	}
	page := w.Body.String()
	for _, want := range []string{
		`rel="canonical" href="https://aumkeeper.com/tools/plan-profit-calculator"`,
		`<dt>Gross profit</dt><dd>$8,000.00</dd>`,
		"These are estimates from the figures you entered, not results.",
		"<td>$69.00</td>",
		"<td>4.5 hours</td><td>$172.50</td>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("GET page lacks %q", want)
		}
	}
	if strings.Contains(page, `data-journey-event="tool_completed"`) {
		t.Error("the opening example is not a completed tool")
	}

	post := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/tools/plan-profit-calculator", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := post(url.Values{"sales": {"$20,000"}, "product_cost": {"60%"}, "hours": {"320"}, "wage": {"15.50"}, "other": {"3500"},
		"locations": {"2"}, "waste": {"5"}, "paid_hours_cut": {"10"}, "added_sales": {"800"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d: %s", rec.Code, rec.Body.String())
	}
	page = rec.Body.String()
	for _, want := range []string{
		`data-journey-event="tool_completed"`,
		`<dt>Net profit</dt><dd class="loss">-$460.00</dd>`,
		"Your expected improvement: $1,075.00 a month",
		"<td>$0.00</td><td>$1,075.00</td><td>$615.00</td><td>—</td><td>—</td>",
		"<td>$69.00</td><td>$1,006.00</td><td>$546.00</td><td>4.5 hours</td><td>$172.50</td>",
		`<td>$5,980.00</td><td class="loss">-$4,905.00</td><td class="loss">-$5,365.00</td><td>385.9 hours<br><span class="hint">more than your paid staff hours</span></td><td>$14,950.00</td>`,
		"$690.00 a week per location, 2 locations.",
		"<dt>Paid staff hours cut</dt><dd>$155.00</dd>",
		"$69.00 a month. Includes Aum, the AI assistant.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("POST page lacks %q", want)
		}
	}
	if strings.Contains(page, "with a paid plan</h2>") || strings.Contains(page, "Leaves out the gains") {
		t.Error("nothing was marked as needing a paid plan")
	}

	// Gains marked as needing a paid plan are left out of Free's row only
	// (the founder's choice, 22 Dec).
	rec = post(url.Values{"sales": {"20000"}, "product_cost": {"60"}, "hours": {"320"}, "wage": {"15.50"}, "other": {"3500"},
		"locations": {"2"}, "waste": {"5"}, "paid_hours_cut": {"10"}, "added_sales": {"800"}, "hours_paid": {"1"}, "sales_paid": {"1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST with paid-only gains: %d", rec.Code)
	}
	page = rec.Body.String()
	for _, want := range []string{
		// Only help from Aum is gated by plan among these gains; online
		// sales work on Free.
		"for a gain you only expect with a paid plan, such as help from Aum.",
		"Your expected improvement: $1,075.00 a month with a paid plan",
		"Without a paid plan: $600.00 a month, leaving out the gains you marked.",
		"Leaves out the gains you marked as needing a paid plan.",
		"<td>$0.00</td><td>$600.00</td><td>$140.00</td><td>—</td><td>—</td>",
		"<td>$69.00</td><td>$1,006.00</td><td>$546.00</td><td>4.5 hours</td><td>$172.50</td>",
		`name="hours_paid" value="1" checked`,
		`name="sales_paid" value="1" checked`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("paid-only POST page lacks %q", want)
		}
	}
	if strings.Contains(page, `name="waste_paid" value="1" checked`) {
		t.Error("waste was not marked as needing a paid plan")
	}

	for name, form := range map[string]url.Values{
		"negative sales":        {"sales": {"-1"}, "product_cost": {"60"}},
		"share over 100":        {"sales": {"100"}, "product_cost": {"101"}},
		"no sales":              {"sales": {"0"}, "product_cost": {"60"}},
		"bad locations":         {"sales": {"100"}, "product_cost": {"60"}, "locations": {"0"}},
		"too many hours cut":    {"sales": {"100"}, "product_cost": {"60"}, "hours": {"10"}, "paid_hours_cut": {"11"}},
		"not a number":          {"sales": {"lots"}, "product_cost": {"60"}},
		"over $100 million":     {"sales": {"100000000.01"}, "product_cost": {"60"}},
		"no product cost":       {"sales": {"100"}},
		"blank product cost":    {"sales": {"100"}, "product_cost": {"  "}},
		"hours cut, no payroll": {"sales": {"100"}, "product_cost": {"60"}, "paid_hours_cut": {"10"}, "wage": {"20"}},
	} {
		rec := post(form)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `role="alert"`) || strings.Contains(rec.Body.String(), "The plans, side by side") {
			t.Errorf("%s: status %d, want 400 with an error and no results", name, rec.Code)
		}
	}
	// What was typed comes back escaped.
	if body := post(url.Values{"sales": {`"><script>x</script>`}}).Body.String(); strings.Contains(body, "<script>x</script>") {
		t.Error("typed input was not escaped")
	}
}

// The calculator follows the launch gates as they stand (#1095 review):
// during early access no plan costs anything and no paid price is shown,
// and Specialist, while Coming soon, has no price, cost or break-even.
func TestPlanProfitPageGates(t *testing.T) {
	ea, cs := domain.EarlyAccess, domain.SpecialistComingSoon
	domain.EarlyAccess, domain.SpecialistComingSoon = true, true
	t.Cleanup(func() { domain.EarlyAccess, domain.SpecialistComingSoon = ea, cs })
	h := NewPlanProfitHandler(featureRenderer(t))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tools/plan-profit-calculator", nil))
	page := w.Body.String()
	for _, want := range []string{
		"AumKeeper is free during early access",
		"Free during early access, with every feature.",
		"Specialist<br><span class=\"hint\">Coming soon.</span></th><td>—</td><td>—</td><td>—</td><td>—</td>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("early access page lacks %q", want)
		}
	}
	for _, never := range []string{"$69.00", "$690.00", "$5,980.00", "$2,990.00", "4.5 hours"} {
		if strings.Contains(page, never) {
			t.Errorf("early access page shows %q", never)
		}
	}

	// Paid plans on sale, Specialist still Coming soon.
	domain.EarlyAccess = false
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tools/plan-profit-calculator", nil))
	page = w.Body.String()
	if !strings.Contains(page, "<td>$69.00</td>") || strings.Contains(page, "$690.00") || strings.Contains(page, "free during early access") {
		t.Error("with paid plans on sale, Intelligent should be priced and Specialist unpriced")
	}
}

// The page describes today truthfully: while early access is on, Aum's help
// is included and the Free comparison is Free after early access. The
// numbers are the same either way (#1353 review).
func TestPlanProfitPagePaidOnlyWording(t *testing.T) {
	ea, cs := domain.EarlyAccess, domain.SpecialistComingSoon
	domain.SpecialistComingSoon = true
	t.Cleanup(func() { domain.EarlyAccess, domain.SpecialistComingSoon = ea, cs })
	h := NewPlanProfitHandler(featureRenderer(t))
	form := url.Values{"sales": {"20000"}, "product_cost": {"60"}, "hours": {"320"}, "wage": {"15.50"}, "other": {"3500"},
		"locations": {"1"}, "waste": {"5"}, "paid_hours_cut": {"10"}, "added_sales": {"800"}, "hours_paid": {"1"}, "sales_paid": {"1"}}
	post := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/tools/plan-profit-calculator", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST status = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	domain.EarlyAccess = true
	page := post()
	for _, want := range []string{
		"Aum's help is included during early access. Tick",
		"Your expected improvement: $1,075.00 a month</h2>",
		"On Free after early access: $600.00 a month, leaving out the gains you marked. Aum's help is included during early access.",
		"Free forever. On Free after early access: no AI assistant. Leaves out the gains you marked as needing a paid plan.",
		"On Free after early access, you get every gain",
		`<dt>Net profit</dt><dd class="loss">-$460.00</dd>`,
		"<td>$0.00</td><td>$600.00</td><td>$140.00</td>",
		"<td>$0.00</td><td>$1,075.00</td><td>$615.00</td>",
		`Needs a paid plan<span class="sr-only"> for product cost saved</span>`,
		`Needs a paid plan<span class="sr-only"> for paid hours cut</span>`,
		`Needs a paid plan<span class="sr-only"> for added sales</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("early access page lacks %q", want)
		}
	}
	for _, never := range []string{"Without a paid plan", "with a paid plan</h2>", "count only for paid plans", "or automation"} {
		if strings.Contains(page, never) {
			t.Errorf("early access page shows %q", never)
		}
	}

	domain.EarlyAccess = false
	page = post()
	for _, want := range []string{
		"Your expected improvement: $1,075.00 a month with a paid plan</h2>",
		"Without a paid plan: $600.00 a month, leaving out the gains you marked.</p>",
		"Free forever. No AI assistant. Leaves out the gains you marked as needing a paid plan.",
		"<td>$0.00</td><td>$600.00</td><td>$140.00</td>",
		"<td>$69.00</td><td>$1,006.00</td><td>$546.00</td>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page after early access lacks %q", want)
		}
	}
	for _, never := range []string{"during early access", "after early access"} {
		if strings.Contains(page, never) {
			t.Errorf("page after early access shows %q", never)
		}
	}
}
