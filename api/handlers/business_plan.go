package handlers

import (
	"context"
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

type planMonth struct {
	Month                 int
	Revenue, Profit, Cash int64
}
type planView struct {
	Idea, Error, BreakEven                   string
	AnnualProfit, FundingGap                 int64
	Capital, Startup, Revenue, Fixed, Margin string
	Months                                   []planMonth
	Market, Pricing, Licensing, Readiness     string
	Industry, Location, Audience             string
	LaunchTasks                              []string
}

var businessPlanPage = template.Must(template.New("business-plan").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Free Business Plan Generator &amp; Startup Calculator | AumKeeper</title><meta name="description" content="Create a free startup planning worksheet with 12-month cash flow, operating profit and break-even estimates. No account required."><link rel="canonical" href="https://aumkeeper.com/tools/business-plan-generator"></head><body><main><h1>Start your business with a plan</h1><p>Free planning worksheet. Enter whole US dollars and an estimated gross margin.</p>{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}<form method="post" action="/tools/business-plan-generator"><p><label>Business idea <input name="idea" required maxlength="200" value="{{.Idea}}"></label></p><p><label>Industry <select name="industry"><option value="">Other / undecided</option><option value="retail" {{if eq .Industry "retail"}}selected{{end}}>Retail</option><option value="food" {{if eq .Industry "food"}}selected{{end}}>Food service</option><option value="service" {{if eq .Industry "service"}}selected{{end}}>Professional services</option><option value="online" {{if eq .Industry "online"}}selected{{end}}>Online commerce</option></select></label></p><p><label>City and state <input name="location" maxlength="120" value="{{.Location}}"></label></p><p><label>Target customers <input name="audience" maxlength="160" value="{{.Audience}}"></label></p><p><label>Available capital ($) <input name="capital" type="number" min="0" max="100000000" required value="{{.Capital}}"></label></p><p><label>Startup expenses ($) <input name="startup" type="number" min="0" max="100000000" required value="{{.Startup}}"></label></p><p><label>Monthly sales ($) <input name="revenue" type="number" min="0" max="100000000" required value="{{.Revenue}}"></label></p><p><label>Monthly fixed expenses ($) <input name="fixed" type="number" min="0" max="100000000" required value="{{.Fixed}}"></label></p><p><label>Gross margin (%) <input name="margin" type="number" min="0" max="100" required value="{{.Margin}}"></label></p><button>Generate free plan</button></form>{{if .Months}}<h2>Business plan: {{.Idea}}</h2><h3>Startup advisor</h3><p>Rule-based guidance, not verified market research or legal advice.</p><h4>Market opportunity</h4><p>{{.Market}}</p>{{if .Audience}}<p>Validate demand with your proposed customers: {{.Audience}}.</p>{{end}}<h4>Pricing strategy</h4><p>{{.Pricing}}</p><h4>Licensing checklist</h4><p>{{.Licensing}}</p>{{if .Location}}<p>Confirm requirements with the relevant authorities in {{.Location}} before opening.</p>{{end}}<h4>Financial readiness</h4><p>{{.Readiness}}</p><h3>90-day execution roadmap</h3><ol><li>Days 1–30: interview customers, compare competitors, obtain supplier quotes and confirm permits.</li><li>Days 31–60: test pricing, establish a budget, set up inventory or service catalog and run a small pilot.</li><li>Days 61–90: review actual sales, margins and cash weekly; expand only if demand and funding support it.</li></ol><h3>Financial summary (USD)</h3><dl><dt>Annual operating profit</dt><dd>{{.AnnualProfit}}</dd><dt>Monthly break-even sales</dt><dd>{{.BreakEven}}</dd><dt>Additional funding needed under these assumptions</dt><dd>{{.FundingGap}}</dd></dl><h3>12-month projection (USD)</h3><table><caption>Constant monthly sales and expenses; negative cash indicates a funding gap.</caption><thead><tr><th>Month</th><th>Sales</th><th>Operating profit</th><th>Ending cash</th></tr></thead><tbody>{{range .Months}}<tr><td>{{.Month}}</td><td>{{.Revenue}}</td><td>{{.Profit}}</td><td>{{.Cash}}</td></tr>{{end}}</tbody></table><p>Illustrative estimates before taxes, financing, working capital changes and owner withdrawals. Gross profit is rounded down to whole dollars. Not a guarantee or AI market research.</p><h3>Proposed workspace launch checklist</h3><p>Review these suggested tasks before creating operational records. No records are created automatically.</p><ul>{{range .LaunchTasks}}<li>{{.}}</li>{{end}}</ul><h3>Ready to run your business?</h3><form method="post" action="/auth/start"><label>Email <input type="email" name="email" required autocomplete="email"></label><button>Create an AumKeeper account</button></form><p>Account creation does not save this worksheet. Print this page to retain a copy.</p>{{end}}<p><a href="/">AumKeeper home</a></p></main></body></html>`))

func BusinessPlanGenerator(w http.ResponseWriter, r *http.Request) {
	businessPlanGenerator(w, r, nil)
}

func BusinessPlanWithMetrics(record func(context.Context)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		businessPlanGenerator(w, r, record)
	}
}

func businessPlanGenerator(w http.ResponseWriter, r *http.Request, record func(context.Context)) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v := planView{}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		v.Idea = strings.TrimSpace(r.PostForm.Get("idea"))
		v.Industry = r.PostForm.Get("industry")
		v.Location = strings.TrimSpace(r.PostForm.Get("location"))
		v.Audience = strings.TrimSpace(r.PostForm.Get("audience"))
		v.Capital = r.PostForm.Get("capital")
		v.Startup = r.PostForm.Get("startup")
		v.Revenue = r.PostForm.Get("revenue")
		v.Fixed = r.PostForm.Get("fixed")
		v.Margin = r.PostForm.Get("margin")
		values := []string{v.Capital, v.Startup, v.Revenue, v.Fixed, v.Margin}
		nums := make([]int64, 5)
		valid := len(v.Idea) > 0 && len(v.Idea) <= 200 && len(v.Location) <= 120 && len(v.Audience) <= 160 && validStartupIndustry(v.Industry)
		for i, s := range values {
			n, err := strconv.ParseInt(s, 10, 64)
			limit := int64(100000000)
			if i == 4 {
				limit = 100
			}
			if err != nil || n < 0 || n > limit {
				valid = false
			}
			nums[i] = n
		}
		if !valid {
			status = http.StatusBadRequest
			v.Error = "Enter a business idea and valid amounts within the displayed limits."
		} else {
			cash := nums[0] - nums[1]
			profit := nums[2]*nums[4]/100 - nums[3]
			v.AnnualProfit = profit * 12
			v.Market, v.Pricing, v.Licensing, v.Readiness = startupAdvice(v.Industry, profit, nums[0]-nums[1])
			v.LaunchTasks = startupLaunchTasks(v.Industry, v.Startup, v.Revenue, v.Fixed)
			if nums[4] > 0 {
				v.BreakEven = strconv.FormatInt((nums[3]*100+nums[4]-1)/nums[4], 10)
			} else if nums[3] == 0 {
				v.BreakEven = "0"
			} else {
				v.BreakEven = "Not attainable at zero margin"
			}
			if cash < 0 {
				v.FundingGap = -cash
			}
			for i := 1; i <= 12; i++ {
				cash += profit
				if -cash > v.FundingGap {
					v.FundingGap = -cash
				}
				v.Months = append(v.Months, planMonth{i, nums[2], profit, cash})
			}
		}
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if status == http.StatusOK && len(v.Months) == 12 && record != nil {
		record(r.Context())
	}
	w.WriteHeader(status)
	_ = businessPlanPage.Execute(w, v)
}
