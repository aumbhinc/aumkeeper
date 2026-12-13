package handlers

import (
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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

func TestApplyTarget(t *testing.T) {
	cases := []struct {
		name                   string
		cost, price, units     string
		target                 string
		wantErr                bool
		wantHas                bool
		wantMin, wantMinMargin float64
	}{
		{"rounds up to the cent", "6", "8", "100", "45", false, true, 10.91, 45.00},
		{"exact price needs no rounding", "5", "8", "10", "50", false, true, 10, 50},
		{"zero target keeps cost", "6", "10", "100", "0", false, true, 6, 0},
		{"price below cost", "12", "10", "100", "20", false, true, 15, 20},
		{"empty target is off", "6", "10", "100", "", false, false, 0, 0},
		{"zero cost cannot solve", "0", "10", "100", "40", true, false, 0, 0},
		{"target of 100 is invalid", "6", "10", "100", "100", true, false, 0, 0},
		{"negative target is invalid", "6", "10", "100", "-5", true, false, 0, 0},
		{"non-numeric target is invalid", "6", "10", "100", "abc", true, false, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := calculateMargin(c.cost, c.price, c.units)
			applyTarget(&d, c.target)
			if (d.Error != "") != c.wantErr {
				t.Fatalf("error = %q, wantErr %v", d.Error, c.wantErr)
			}
			if d.HasTarget != c.wantHas {
				t.Fatalf("HasTarget = %v, want %v", d.HasTarget, c.wantHas)
			}
			if !c.wantHas {
				return
			}
			if math.Abs(d.MinPrice-c.wantMin) > 1e-9 {
				t.Errorf("MinPrice = %v, want %v", d.MinPrice, c.wantMin)
			}
			tgt, _ := strconv.ParseFloat(c.target, 64)
			if d.MinMargin+1e-9 < tgt || math.Abs(d.MinMargin-c.wantMinMargin) > 0.005 {
				t.Errorf("MinMargin = %.4f, want %v and at least the target", d.MinMargin, c.wantMinMargin)
			}
		})
	}
}

func TestTargetMonthlyTotals(t *testing.T) {
	d := calculateMargin("6", "8", "100")
	applyTarget(&d, "45")
	// Current: $2 profit x 100 = $200. Target price $10.91: $4.91 x 100 = $491.
	if math.Abs(d.Total-200) > 1e-9 || math.Abs(d.MinTotal-491) > 1e-6 {
		t.Fatalf("totals: current %v, target %v", d.Total, d.MinTotal)
	}
}

func TestProfitMarginTargetPage(t *testing.T) {
	form := url.Values{"cost": {"6"}, "price": {"8"}, "units": {"100"}, "target": {"45"}}
	req := httptest.NewRequest(http.MethodPost, "/tools/profit-margin-calculator", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	NewProfitMarginHandler(featureRenderer(t)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"Charge at least <strong>$10.91</strong>", "Price for a 45.00% margin", "Target price"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestProfitMarginTargetErrorStatus(t *testing.T) {
	form := url.Values{"cost": {"0"}, "price": {"8"}, "units": {"100"}, "target": {"40"}}
	req := httptest.NewRequest(http.MethodPost, "/tools/profit-margin-calculator", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	NewProfitMarginHandler(featureRenderer(t)).ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unit cost above zero") {
		t.Fatalf("status %d, body missing error", w.Code)
	}
}

func TestApplyTargetHandoff(t *testing.T) {
	d := calculateMargin("6", "8", "100")
	applyTarget(&d, "45")
	if !d.CanHandoff || d.HandoffMargin != 45 || d.HandoffRevenue != 1091 {
		t.Fatalf("handoff: %+v", d)
	}
	d = calculateMargin("6", "8", "100")
	applyTarget(&d, "45.6")
	if d.HandoffMargin != 46 {
		t.Fatalf("margin should round to a whole percent, got %d", d.HandoffMargin)
	}
	d = calculateMargin("1000000", "10", "1000000")
	applyTarget(&d, "50")
	if d.CanHandoff {
		t.Fatalf("handoff offered above the generator's limit: %+v", d)
	}
	d = calculateMargin("6", "8", "100")
	if d.CanHandoff {
		t.Fatal("handoff offered without a target")
	}
}

func TestProfitMarginHandoffButton(t *testing.T) {
	form := url.Values{"cost": {"6"}, "price": {"8"}, "units": {"100"}, "target": {"45"}}
	req := httptest.NewRequest(http.MethodPost, "/tools/profit-margin-calculator", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	NewProfitMarginHandler(featureRenderer(t)).ServeHTTP(w, req)
	body := w.Body.String()
	for _, want := range []string{`formaction="/tools/business-plan-generator"`, `name="margin" value="45"`, `name="revenue" value="1091"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestBusinessPlanHandoffPrefillsWithoutErrors(t *testing.T) {
	form := url.Values{"handoff": {"1"}, "margin": {"45"}, "revenue": {"1091"}}
	req := httptest.NewRequest(http.MethodPost, "/tools/business-plan-generator", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	NewBusinessPlanHandler(featureRenderer(t), nil).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{`name="margin"`, `value="45"`, `value="1091"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, `class="form-summary" role="alert"`) {
		t.Error("handoff showed a validation summary")
	}
	// The script also contains aria-invalid, so compare with a plain visit.
	plain := httptest.NewRecorder()
	NewBusinessPlanHandler(featureRenderer(t), nil).ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/tools/business-plan-generator", nil))
	if got, want := strings.Count(body, `aria-invalid="true"`), strings.Count(plain.Body.String(), `aria-invalid="true"`); got != want {
		t.Errorf("handoff marks %d fields invalid, a plain visit marks %d", got, want)
	}
}
