package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCalculateMargin(t *testing.T) {
	d := calculateMargin("6", "10", "100")
	if !d.Ready || d.Margin != 40 || d.Profit != 4 || d.Revenue != 1000 || d.Total != 400 {
		t.Fatalf("unexpected result: %+v", d)
	}
	if d := calculateMargin("0", "10", "1"); !d.Ready || d.HasMarkup {
		t.Fatalf("zero cost: %+v", d)
	}
	if d := calculateMargin("12", "10", "2"); !d.Ready || d.Total != -4 {
		t.Fatalf("loss: %+v", d)
	}
	for _, v := range []string{"0", "-1", "NaN", "Inf", "bad"} {
		if calculateMargin("6", v, "1").Ready {
			t.Errorf("accepted invalid price %q", v)
		}
	}
}

func TestProfitMarginPublicPage(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/tools/profit-margin-calculator", nil)
	w := httptest.NewRecorder()
	NewProfitMarginHandler(featureRenderer(t)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	for _, want := range []string{
		`rel="canonical" href="https://aumkeeper.com/tools/profit-margin-calculator"`,
		`property="og:title"`,
		"Margin vs. markup",
		"40.00%",
		"66.67%",
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}
