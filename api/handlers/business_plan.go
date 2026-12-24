package handlers

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// BusinessPlanHandler serves the free business plan tool
// (GET and POST /tools/business-plan-generator).
//
// The job: someone with a business idea wants to know, before spending
// money, whether they can afford to start and whether it will earn
// anything, and what to do next. The page answers that first (a one-line
// verdict and four numbers), then shows the detail. Nothing is stored.
type BusinessPlanHandler struct {
	Renderer *render.Renderer
	// Record counts a generated plan; nil records nothing.
	Record func(context.Context)
}

func NewBusinessPlanHandler(renderer *render.Renderer, record func(context.Context)) *BusinessPlanHandler {
	return &BusinessPlanHandler{Renderer: renderer, Record: record}
}

const planMaxAmount = 100_000_000

// planAmountFields are the numeric inputs, in form order.
var planAmountFields = []struct{ name, msg string }{
	{"capital", "Enter the money you have to start, in whole dollars (0 to 100,000,000)."},
	{"startup", "Enter your one-time startup costs, in whole dollars (0 to 100,000,000)."},
	{"revenue", "Enter expected monthly sales, in whole dollars (0 to 100,000,000)."},
	{"fixed", "Enter monthly fixed costs, in whole dollars (0 to 100,000,000)."},
	{"margin", "Enter a gross margin from 0 to 100."},
}

func (h *BusinessPlanHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	v := &render.BusinessPlanView{}
	errs := map[string]string{}
	status := http.StatusOK
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("handoff") == "1" {
			// Handoff from the profit calculator: prefill the form for the
			// person to edit. Nothing is validated, calculated or recorded yet.
			prefillBusinessPlan(v, r.PostForm)
			h.Renderer.RenderStatus(w, http.StatusOK, "business_plan", &render.RenderData{
				Title:        "Free Business Plan Generator & Startup Calculator | AumKeeper",
				Page:         "tool-business-plan",
				Errors:       errs,
				BusinessPlan: v,
			})
			return
		}
		if !buildBusinessPlan(v, r.PostForm, errs) {
			status = http.StatusBadRequest
		}
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if v.Ready && h.Record != nil {
		h.Record(r.Context())
	}
	h.Renderer.RenderStatus(w, status, "business_plan", &render.RenderData{
		Title:        "Free Business Plan Generator & Startup Calculator | AumKeeper",
		Page:         "tool-business-plan",
		Errors:       errs,
		BusinessPlan: v,
	})
}

// parsePlanAmount reads a whole number, forgiving "$", "," and "%".
func parsePlanAmount(s string, max int64) (int64, bool) {
	s = strings.NewReplacer("$", "", ",", "", "%", "", " ", "").Replace(s)
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0 && n <= max
}

// prefillBusinessPlan copies the form's values into v without validating
// them. Used only for the handoff, where the person edits before submitting.
func prefillBusinessPlan(v *render.BusinessPlanView, f map[string][]string) {
	get := func(k string) string {
		if vals := f[k]; len(vals) > 0 {
			return strings.TrimSpace(vals[0])
		}
		return ""
	}
	v.Idea, v.Industry, v.Location, v.Audience, v.Stage = get("idea"), get("industry"), get("location"), get("audience"), get("stage")
	v.Capital, v.Startup, v.Revenue, v.Fixed, v.Margin = get("capital"), get("startup"), get("revenue"), get("fixed"), get("margin")
}

// buildBusinessPlan validates the form into v and errs and, when every
// field is valid, calculates the plan. It reports whether the input was valid.
func buildBusinessPlan(v *render.BusinessPlanView, f map[string][]string, errs map[string]string) bool {
	get := func(k string) string {
		if vals := f[k]; len(vals) > 0 {
			return strings.TrimSpace(vals[0])
		}
		return ""
	}
	v.Idea, v.Industry, v.Location, v.Audience, v.Stage = get("idea"), get("industry"), get("location"), get("audience"), get("stage")
	v.Capital, v.Startup, v.Revenue, v.Fixed, v.Margin = get("capital"), get("startup"), get("revenue"), get("fixed"), get("margin")

	switch {
	case v.Idea == "":
		errs["idea"] = "Describe your business idea in a few words."
	case len(v.Idea) > 200:
		errs["idea"] = "Keep the idea under 200 characters."
	}
	if !validStartupIndustry(v.Industry) {
		errs["industry"] = "Choose an industry from the list."
	}
	if !validPlanStage(v.Stage) {
		errs["stage"] = "Choose where you are from the list."
	}
	if len(v.Location) > 120 {
		errs["location"] = "Keep the city and state under 120 characters."
	}
	if len(v.Audience) > 160 {
		errs["audience"] = "Keep target customers under 160 characters."
	}
	raw := []string{v.Capital, v.Startup, v.Revenue, v.Fixed, v.Margin}
	nums := make([]int64, len(raw))
	for i, fld := range planAmountFields {
		limit := int64(planMaxAmount)
		if fld.name == "margin" {
			limit = 100
		}
		n, ok := parsePlanAmount(raw[i], limit)
		if !ok {
			errs[fld.name] = fld.msg
		}
		nums[i] = n
	}
	if len(errs) > 0 {
		if len(errs) == 1 {
			v.Error = "One field needs a fix before we can build your plan."
		} else {
			v.Error = strconv.Itoa(len(errs)) + " fields need a fix before we can build your plan."
		}
		return false
	}

	capital, startup, revenue, fixed, margin := nums[0], nums[1], nums[2], nums[3], nums[4]
	cash := capital - startup
	profit := revenue*margin/100 - fixed
	v.Market, v.Pricing, v.Licensing, v.Readiness = startupAdvice(v.Industry, profit, cash)
	v.LaunchTasks = startupLaunchTasks(v.Industry, startup, revenue, fixed)
	v.RoadmapEvidence = render.PractitionerMethod
	v.NextSteps = startupNextSteps(capital, startup, revenue, fixed, margin, v.Stage)

	switch {
	case margin > 0:
		v.BreakEven = render.WholeUSD((fixed*100 + margin - 1) / margin)
	case fixed == 0:
		v.BreakEven = render.WholeUSD(0)
	default:
		v.BreakEven = "Not reachable at 0% margin"
		v.NoBreakEven = true
	}

	var gap int64
	if cash < 0 {
		gap = -cash
	}
	for i := 1; i <= 12; i++ {
		cash += profit
		if -cash > gap {
			gap = -cash
		}
		v.Months = append(v.Months, render.BusinessPlanMonth{
			Month: i, Sales: render.WholeUSD(revenue), Profit: render.WholeUSD(profit), Cash: render.WholeUSD(cash),
			LossMonth: profit < 0, NegCash: cash < 0,
		})
	}

	worst, base, best := domain.PlanCases(domain.PlanInput{Capital: capital, Startup: startup, Revenue: revenue, Fixed: fixed, MarginPct: margin})
	v.Cases = []render.BusinessPlanCase{planCaseView("Worst case", worst), planCaseView("Your numbers", base), planCaseView("Best case", best)}

	v.MonthlyProfit = render.WholeUSD(profit)
	v.AnnualProfit = render.WholeUSD(profit * 12)
	v.FundingGap = render.WholeUSD(gap)
	v.EndingCash = render.WholeUSD(cash)
	v.Loss, v.Short, v.EndsNegative = profit < 0, gap > 0, cash < 0

	switch {
	case profit < 0:
		v.Tone = "bad"
		v.Verdict = "At these numbers the business loses " + render.WholeUSD(-profit) + " a month. Raise sales or margin, or cut fixed costs, before you commit money."
	case profit == 0:
		v.Tone = "warn"
		v.Verdict = "At these numbers the business only breaks even. Look for higher sales or margin before you commit money."
	case gap > 0:
		v.Tone = "warn"
		v.Verdict = "The business earns " + v.MonthlyProfit + " a month, but you need " + v.FundingGap + " more to get through the first year."
	default:
		v.Tone = "good"
		v.Verdict = "The business earns " + v.MonthlyProfit + " a month, and the money you have covers startup costs."
	}
	v.Ready = true
	return true
}

func planCaseView(name string, c domain.PlanCase) render.BusinessPlanCase {
	v := render.BusinessPlanCase{
		Name: name, Sales: render.WholeUSD(c.Revenue), Startup: render.WholeUSD(c.Startup),
		Profit: render.WholeUSD(c.MonthlyProfit), Gap: "None", Cash: render.WholeUSD(c.EndingCash),
		Loss: c.MonthlyProfit < 0, Short: c.FundingGap > 0, NegCash: c.EndingCash < 0,
	}
	if c.FundingGap > 0 {
		v.Gap = render.WholeUSD(c.FundingGap)
	}
	switch {
	case c.PaysBack && c.PaybackMonths == 0:
		v.Payback = "No startup costs"
	case c.PaysBack:
		v.Payback = "Month " + strconv.FormatInt(c.PaybackMonths, 10)
	case c.MonthlyProfit > 0:
		v.Payback = "After " + strconv.Itoa(domain.MaxPlanPaybackMonth/12) + " years"
	default:
		v.Payback = "Not at these numbers"
	}
	return v
}
