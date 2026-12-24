package handlers

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

func postPlan(t *testing.T, form url.Values) (int, string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/tools/business-plan-generator", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	NewBusinessPlanHandler(featureRenderer(t), nil).ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func planForm(margin string) url.Values {
	return url.Values{"idea": {"<script>alert(1)</script>"}, "capital": {"2000"}, "startup": {"1000"}, "revenue": {"2000"}, "fixed": {"500"}, "margin": {margin}}
}

func TestBusinessPlanGenerator(t *testing.T) {
	for _, tc := range []struct {
		name, margin string
		status       int
		want         []string
	}{
		{"projection", "50", 200, []string{"<tr><td>12</td><td>$2,000</td><td>$500</td><td>$7,000</td></tr>", `class="verdict good"`, "earns $500 a month"}},
		{"invalid", "101", 400, []string{`role="alert"`, `id="bp-margin-err"`, `aria-invalid="true"`, "Enter a gross margin from 0 to 100."}},
		{"negative", "-1", 400, []string{`role="alert"`, `id="bp-margin-err"`}},
		{"zero margin", "0", 200, []string{"Not reachable at 0% margin", `class="verdict bad"`, "loses $500 a month"}},
		{"round up break even", "30", 200, []string{"<dd>$1,667</dd>"}},
		{"funding gap", "10", 200, []string{`<dd class="neg">$2,600</dd>`, `class="neg">−$2,600</td>`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := postPlan(t, planForm(tc.margin))
			if code != tc.status {
				t.Fatalf("status %d, want %d", code, tc.status)
			}
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("missing %q", w)
				}
			}
			if strings.Contains(body, "<script>alert") {
				t.Fatal("unescaped input")
			}
			if !strings.Contains(body, `action="/auth/start"`) {
				t.Fatal("missing signup CTA")
			}
		})
	}
}

// #466: the plan shows a worst and a best case beside the visitor's own
// numbers, which match the figures at the top of the page.
func TestBusinessPlanCases(t *testing.T) {
	form := url.Values{"idea": {"Coffee cart"}, "capital": {"25000"}, "startup": {"15000"}, "revenue": {"12000"}, "fixed": {"4000"}, "margin": {"45"}}
	code, body := postPlan(t, form)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{
		`<th scope="col">Worst case</th><th scope="col">Your numbers</th><th scope="col">Best case</th>`,
		`<th scope="row">Monthly sales</th><td>$9,000</td><td>$12,000</td><td>$15,000</td>`,
		`<th scope="row">Startup costs</th><td>$18,000</td><td>$15,000</td><td>$15,000</td>`,
		`<th scope="row">Monthly profit</th><td>$50</td><td>$1,400</td><td>$2,750</td>`,
		`<th scope="row">Startup costs earned back</th><td>After 10 years</td><td>Month 11</td><td>Month 6</td>`,
		`<th scope="row">Extra money needed</th><td>None</td><td>None</td><td>None</td>`,
		`<th scope="row">Cash after 12 months</th><td>$7,600</td><td>$26,800</td><td>$43,000</td>`,
		"<tr><td>12</td><td>$12,000</td><td>$1,400</td><td>$26,800</td></tr>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	form.Set("margin", "0")
	if _, body = postPlan(t, form); !strings.Contains(body, `<td>Not at these numbers</td>`) || !strings.Contains(body, `<td class="neg">−$4,000</td>`) {
		t.Error("a losing plan should say the costs are not earned back and show the loss in red")
	}
	form.Set("startup", "0")
	form.Set("margin", "45")
	if _, body = postPlan(t, form); !strings.Contains(body, `<td>No startup costs</td>`) {
		t.Error("a plan without startup costs has nothing to earn back")
	}
}

// A failed submit keeps what was typed and marks only the bad fields.
func TestBusinessPlanKeepsInputOnError(t *testing.T) {
	form := planForm("50")
	form.Set("idea", "")
	form.Set("location", "Austin, TX")
	form.Set("capital", "abc")
	code, body := postPlan(t, form)
	if code != 400 {
		t.Fatalf("status %d", code)
	}
	for _, w := range []string{"2 fields need a fix", `id="bp-idea-err"`, `id="bp-capital-err"`, `value="Austin, TX"`, `value="2000"`} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
	if strings.Contains(body, `id="bp-revenue-err"`) || strings.Contains(body, `id="plan"`) {
		t.Error("valid fields flagged or plan shown on error")
	}
}

// Amounts typed with "$", "," or "%" still work.
func TestBusinessPlanForgivingAmounts(t *testing.T) {
	form := planForm("50%")
	form.Set("capital", "$2,000")
	if code, body := postPlan(t, form); code != 200 || !strings.Contains(body, "$7,000") {
		t.Fatalf("status %d", code)
	}
}

func TestBusinessPlanGET(t *testing.T) {
	w := httptest.NewRecorder()
	NewBusinessPlanHandler(featureRenderer(t), nil).ServeHTTP(w, httptest.NewRequest("GET", "/tools/business-plan-generator", nil))
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected GET response")
	}
	for _, want := range []string{`class="nav"`, "Will your business idea make money?", `id="bp-idea"`, `<footer class="site-footer">`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, `role="alert"`) {
		t.Error("error shown before submit")
	}
}

func TestWholeUSD(t *testing.T) {
	for in, want := range map[int64]string{0: "$0", 999: "$999", 1667: "$1,667", -2600: "−$2,600", 100000000: "$100,000,000"} {
		if got := render.WholeUSD(in); got != want {
			t.Errorf("WholeUSD(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestPlanCardOnlyAfterSuccessfulPlan(t *testing.T) {
	for _, margin := range []string{"50", "101"} {
		_, body := postPlan(t, planForm(margin))
		for _, fragment := range []string{`data-preview="plan"`, `href="#tasks-h"`} {
			if strings.Contains(body, fragment) != (margin == "50") {
				t.Errorf("unexpected %s for margin %s", fragment, margin)
			}
		}
		if !strings.Contains(body, `data-preview="challenge"`) || !strings.Contains(body, `download="AumKeeper.png"`) {
			t.Error("missing public challenge or download fallback")
		}
	}
}

func TestBusinessPlanNextSteps(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		capital, startup, revenue, fixed, margin int64
		first                                    string
		wantFields                               []string
	}{
		{"healthy", 5000, 1000, 4000, 500, 50, "revenue", []string{"revenue", "startup", "margin"}},
		{"thin margin", 5000, 1000, 4000, 500, 20, "revenue", []string{"revenue", "margin", "startup"}},
		{"loss", 5000, 1000, 1000, 800, 40, "margin", []string{"margin", "fixed", "revenue"}},
		{"short on cash", 500, 1000, 4000, 500, 50, "fixed", []string{"fixed", "startup", "revenue"}},
		{"no startup cost", 0, 0, 4000, 500, 50, "revenue", []string{"revenue", "margin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := startupNextSteps(tc.capital, tc.startup, tc.revenue, tc.fixed, tc.margin, "")
			if len(got) == 0 || len(got) > 3 {
				t.Fatalf("want 1-3 steps, got %d", len(got))
			}
			if got[0].Field != tc.first {
				t.Errorf("first step = %q, want %q", got[0].Field, tc.first)
			}
			seen := map[string]bool{}
			for i, s := range got {
				if seen[s.Field] {
					t.Errorf("duplicate step for %q", s.Field)
				}
				seen[s.Field] = true
				if s.Why == "" || s.Do == "" || s.Record == "" {
					t.Errorf("step %d is missing why, what to do or what to record", i)
				}
				if i < len(tc.wantFields) && s.Field != tc.wantFields[i] {
					t.Errorf("step %d = %q, want %q", i, s.Field, tc.wantFields[i])
				}
			}
		})
	}
}

func TestBusinessPlanShowsNextStepsOnlyWhenReady(t *testing.T) {
	_, body := postPlan(t, planForm("50"))
	for _, want := range []string{"Make your plan stronger", "Start here", `href="#bp-revenue"`, "Write down:"} {
		if !strings.Contains(body, want) {
			t.Errorf("plan missing %q", want)
		}
	}
	_, bad := postPlan(t, planForm("101"))
	if strings.Contains(bad, "Make your plan stronger") {
		t.Error("an incomplete plan must not show next steps")
	}
}

func TestBusinessPlanRecommendationEvidence(t *testing.T) {
	for _, industry := range []string{"", "retail", "food", "service", "online"} {
		form := planForm("50")
		form.Set("industry", industry)
		code, body := postPlan(t, form)
		if code != 200 {
			t.Fatalf("industry %q got status %d", industry, code)
		}
		sections := []struct {
			id    string
			count int
		}{
			{"next-h", 3},
			{"advice-h", 4},
			{"road-h", 1},
			{"tasks-h", 7},
		}
		for _, section := range sections {
			_, rest, found := strings.Cut(body, `aria-labelledby="`+section.id+`"`)
			content, _, closed := strings.Cut(rest, "</section>")
			if got := strings.Count(content, `class="plan-evidence"`); !found || !closed || got != section.count {
				t.Errorf("industry %q, section %s: found %d evidence labels, want %d", industry, section.id, got, section.count)
			}
		}
		for _, label := range []string{"Practitioner method", "AumKeeper estimate", "Untested assumption"} {
			if !strings.Contains(body, "<strong>"+label+"</strong>") {
				t.Errorf("industry %q: missing evidence label %q", industry, label)
			}
		}
		for _, claim := range []string{"proven to work", "guaranteed to work", "guaranteed results", "scientifically proven"} {
			if strings.Contains(strings.ToLower(body), claim) {
				t.Errorf("industry %q: unsupported claim %q", industry, claim)
			}
		}
	}
}

func TestStartupNextStepsByStage(t *testing.T) {
	// The same healthy numbers give different first checks by stage.
	first := func(stage string) []string {
		t.Helper()
		var keys []string
		seen := map[string]bool{}
		for _, s := range startupNextSteps(5000, 1000, 4000, 500, 50, stage) {
			if s.Key == "" || seen[s.Key] || s.Why == "" || s.Do == "" || s.Record == "" {
				t.Errorf("stage %q: bad step %+v", stage, s)
			}
			seen[s.Key] = true
			keys = append(keys, s.Key)
		}
		if len(keys) == 0 || len(keys) > 3 {
			t.Errorf("stage %q: %d steps", stage, len(keys))
		}
		return keys
	}
	if got := first("idea"); got[0] != "demand" {
		t.Errorf("idea: %v", got)
	}
	if got := first(StageLaunching); got[0] != "costs" || got[1] != "setup" {
		t.Errorf("launching: %v", got)
	}
	if got := first(StageExisting); got[0] != "actuals" {
		t.Errorf("existing: %v", got)
	}
	// Losing money puts the price first at every stage.
	for _, stage := range []string{"idea", StageLaunching, StageExisting} {
		if got := startupNextSteps(5000, 1000, 1000, 800, 40, stage); got[0].Key != "pricing" {
			t.Errorf("%s with a loss: first is %q", stage, got[0].Key)
		}
	}
	// A stage can only rebuild the checks it can show.
	if _, ok := planStepByKey("setup", StageExisting); ok {
		t.Error("an existing business should not get the opening paperwork check")
	}
	if _, ok := planStepByKey("setup", StageLaunching); !ok {
		t.Error("a launching business should")
	}
}

func TestBusinessPlanStageAndSaveForm(t *testing.T) {
	form := planForm("50")
	form.Set("stage", "existing")
	form.Set("idea", "Corner shop")
	code, body := postPlan(t, form)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	_, saveForm, found := strings.Cut(body, `action="/plan-tasks/handoff"`)
	saveForm, _, _ = strings.Cut(saveForm, "</form>")
	if !found {
		t.Fatal("missing Save plan and start these tasks form")
	}
	for _, want := range []string{"Save plan and start these tasks", `name="stage" value="existing"`, `name="key" value="actuals"`, "before anything is created"} {
		if !strings.Contains(body, want) {
			t.Errorf("page misses %q", want)
		}
	}
	// Plan numbers are not carried by the form.
	for _, secret := range []string{`name="capital"`, `name="revenue"`, `name="fixed"`, `name="margin"`} {
		if strings.Contains(saveForm, secret) {
			t.Errorf("the save form carries %s", secret)
		}
	}
	form.Set("stage", "retired")
	if code, body := postPlan(t, form); code != 400 || !strings.Contains(body, `id="bp-stage-err"`) {
		t.Errorf("unknown stage: %d", code)
	}
	_, bad := postPlan(t, planForm("101"))
	if strings.Contains(bad, "/plan-tasks/handoff") {
		t.Error("an incomplete plan must not offer to save")
	}
}
