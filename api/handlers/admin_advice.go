package handlers

import (
	"context"
	"html/template"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/growth"
	"aumkeeper/internal/repository"
)

// AdminAdvicePath is the staff scoreboard of the recommendations (#1575).
const AdminAdvicePath = "/admin/advice"

// AdminAdvice reads what the scoreboard shows.
type AdminAdvice struct {
	IsAdmin func(email string) bool
	Score   func(context.Context, time.Time) (repository.AdviceScore, error)
	Timing  func(context.Context) ([]growth.TaskRow, error)
	AICost  func(context.Context) (domain.AIEconomics, error)
}

var adminAdviceTmpl = template.Must(template.New("admin_advice").Funcs(template.FuncMap{
	"seconds": func(s float64) int { return int(s + 0.5) },
}).Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Recommendations: are they worth it?</title>
  <style>
    body{margin:0;font:1rem/1.5 system-ui,sans-serif;color-scheme:light dark}
    main{box-sizing:border-box;max-width:56rem;margin:auto;padding:1rem;overflow-wrap:anywhere}
    .scroll{overflow-x:auto}
    table{border-collapse:collapse;width:100%;font-variant-numeric:tabular-nums}
    th,td{padding:.4rem .5rem;text-align:right;border-bottom:1px solid GrayText}
    th:first-child,td:first-child{text-align:left}
    a{display:inline-flex;align-items:center;min-height:44px}
  </style>
</head>
<body>
<main>
  <h1>Recommendations: are they worth it?</h1>
  <p>Counts only. A figure appears once {{ .Min }} businesses are behind it. Estimates are never added up as results.</p>

  <h2>Answers in the last 90 days</h2>
  <p>{{ .Score.Businesses }} business{{ if ne .Score.Businesses 1 }}es{{ end }} answered at least one recommendation.</p>
  {{ if .Kinds }}<div class="scroll"><table>
  <thead><tr><th scope="col">Recommendation</th><th scope="col">Businesses</th><th scope="col">Will do</th><th scope="col">Later</th><th scope="col">No</th></tr></thead>
  <tbody>{{ range .Kinds }}<tr><td>{{ .Kind }}</td><td>{{ .Businesses }}</td><td>{{ .Approved }}</td><td>{{ .Postponed }}</td><td>{{ .Rejected }}</td></tr>{{ end }}</tbody></table></div>{{ end }}
  {{ if .Hidden }}<p>{{ .Hidden }} kind{{ if ne .Hidden 1 }}s{{ end }} not shown: fewer than {{ .Min }} businesses answered.</p>{{ end }}

  <h2>What happened after "I'll do this"</h2>
  {{ if ge .Score.MeasuredBusinesses .Min }}
  <p>Gross profit of the product, four weeks after against four weeks before: higher {{ .Score.Rose }}, lower {{ .Score.Fell }}, the same {{ .Score.Same }}, of {{ .Score.Measured }} measured. Other things change too, so this isn't proof of cause.</p>
  {{ else }}<p>Not shown yet: {{ .Score.MeasuredBusinesses }} of {{ .Min }} businesses have a result.</p>{{ end }}
  {{ if ge .Score.ApprovedBusinesses .Min }}<p>Too early to measure: {{ .Score.TooEarly }}. Can't be measured, because a cost is missing or the product was new: {{ .Score.CantTell }}.</p>{{ end }}

  <h2>Forecast accuracy</h2>
  {{ if ge .Score.ForecastBusinesses .Min }}
  <p>Of {{ .Score.ForecastProducts }} products in {{ .Score.ForecastBusinesses }} businesses, {{ .Score.ForecastClose }} sold within a quarter of what was expected four weeks earlier.</p>
  {{ else }}<p>Not shown yet: {{ .Score.ForecastBusinesses }} of {{ .Min }} businesses have enough products to check.</p>{{ end }}
  {{ if .Score.Truncated }}<p>Results and forecasts cover the first 200 businesses only.</p>{{ end }}

  <h2>Owner time saved</h2>
  <p>From timed sessions with people who agreed to them, where timing is switched on. Only each person's first try counts. A task needs {{ .MinPeople }} people who finished it each way. Half should start with each way, or practice still looks like time saved.</p>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Task</th><th scope="col">Usual way</th><th scope="col">New pages</th><th scope="col">Saved</th></tr></thead>
  <tbody>{{ range .Saved }}<tr><td>{{ .Label }}</td>
    {{ if .Known }}<td>{{ seconds .UsualSeconds }} s ({{ .UsualPeople }} people, {{ .UsualFinished }}% finished)</td><td>{{ seconds .NewSeconds }} s ({{ .NewPeople }} people, {{ .NewFinished }}% finished)</td><td>{{ if .FewerFinished }}None claimed: fewer finished the new way{{ else }}{{ seconds .SavedSeconds }} s{{ end }}</td>
    {{ else }}<td>{{ .UsualPeople }} people</td><td>{{ .NewPeople }} people</td><td>Not known yet</td>{{ end }}</tr>{{ end }}</tbody></table></div>

  <h2>What it costs in AI</h2>
  <p>Recommendations and the brief use no AI model, so they cost nothing in AI. Everything else that does came to {{ .AI }} so far this month, by AumKeeper's own price table. <a href="/admin/ai-economics">AI spending</a></p>
  <a href="/admin">Back to administration</a>
</main>
</body>
</html>`))

// NewAdminAdviceHandler serves GET /admin/advice to platform staff; everyone
// else gets 404.
func NewAdminAdviceHandler(a AdminAdvice) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || a.IsAdmin == nil || !a.IsAdmin(acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		score, err := a.Score(ctx, time.Now())
		var rows []growth.TaskRow
		if err == nil {
			rows, err = a.Timing(ctx)
		}
		var ai domain.AIEconomics
		if err == nil {
			ai, err = a.AICost(ctx)
		}
		if err != nil {
			log.Println("❌ admin advice:", err)
			http.Error(w, "The scoreboard can't be loaded right now. Try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		data := map[string]any{"Score": score, "Min": repository.MinScoreBusinesses, "MinPeople": growth.MinTimedPeople,
			"Saved": growth.TimeSaved(rows), "AI": usd(domain.CentsUp(ai.TotalMillicents()))}
		var shown []repository.AdviceKindScore
		hidden := 0
		for _, k := range score.Kinds {
			if k.Businesses < repository.MinScoreBusinesses {
				hidden++
				continue
			}
			shown = append(shown, k)
		}
		data["Kinds"], data["Hidden"] = shown, hidden
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := adminAdviceTmpl.Execute(w, data); err != nil {
			log.Println("❌ admin advice page:", err)
		}
	})
}
