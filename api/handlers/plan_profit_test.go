package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The public plan profitability calculator (#625) opens with an example,
// compares the three plans from the owner's own figures, labels every
// result as an estimate, and refuses figures it can't use.
func TestPlanProfitPage(t *testing.T) {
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
		"locations": {"2"}, "waste": {"5"}, "hours_saved": {"10"}, "added_sales": {"800"}})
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
		`<td>$5,980.00</td><td class="loss">-$4,905.00</td><td class="loss">-$5,365.00</td><td>385.9 hours</td><td>$14,950.00</td>`,
		"$690.00 a week per location, 2 locations. Not yet open for orders.",
		"$69.00 a month. Includes Aum, the AI assistant.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("POST page lacks %q", want)
		}
	}

	for name, form := range map[string]url.Values{
		"negative sales":    {"sales": {"-1"}},
		"share over 100":    {"sales": {"100"}, "product_cost": {"101"}},
		"no sales":          {"sales": {"0"}},
		"bad locations":     {"sales": {"100"}, "locations": {"0"}},
		"too many hours":    {"sales": {"100"}, "hours": {"10"}, "hours_saved": {"11"}},
		"not a number":      {"sales": {"lots"}},
		"over $100 million": {"sales": {"100000000.01"}},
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
