package handlers

import "html/template"

const questionnaireStyle = `<style>
:root{color-scheme:light dark;--bg:#f5f6fa;--card:#fff;--text:#0b0c0e;--muted:#4b5563;--line:#cfd4dc;--act:#1e3a8a;--on:#fff;--bad:#b42318;--good:#166534}
@media(prefers-color-scheme:dark){:root{--bg:#000;--card:#1c1c1e;--text:#f2f2f7;--muted:#a1a1aa;--line:#48484a;--act:#9db4ff;--on:#0b0c0e;--bad:#ff8a80;--good:#7ee2a8}}
*{box-sizing:border-box}body{font:17px/1.5 system-ui,sans-serif;margin:0;background:var(--bg);color:var(--text);overflow-wrap:anywhere}
main{max-width:42rem;margin:0 auto;padding:20px 16px 96px}h1{font-size:26px;line-height:1.2;margin:8px 0}h2{font-size:19px;margin:0 0 4px}
a{color:var(--act)}.card{background:var(--card);border-radius:16px;padding:16px;margin:14px 0}.note{color:var(--muted);font-size:15px;margin:4px 0 10px}
input,textarea,select{font:inherit;width:100%;min-height:48px;padding:10px 12px;border:1px solid var(--line);border-radius:12px;background:var(--card);color:inherit}
textarea{min-height:104px}input[type=checkbox]{width:24px;min-height:24px;height:24px;flex:none;margin:0}input[type=file]{padding:9px}
label.tick{display:flex;gap:10px;align-items:flex-start;margin-top:12px}button,.btn{font:inherit;font-weight:600;min-height:48px;padding:10px 20px;border:1px solid var(--act);border-radius:14px;background:var(--act);color:var(--on);display:inline-flex;align-items:center;text-decoration:none;cursor:pointer}
button.plain,.btn.plain{background:none;color:var(--act)}button.big{width:100%;justify-content:center}.known{color:var(--good);font-size:15px;margin:6px 0 0}.err{color:var(--bad);margin:6px 0 0}
.day{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:4px 8px;align-items:center;margin:12px 0}.day span{grid-column:1/-1}.day input{min-width:0}.shots{display:flex;flex-wrap:wrap;gap:10px;margin:10px 0}.shots figure{margin:0;width:104px;text-align:center}
.shots img,.shots .pdf{width:104px;height:104px;object-fit:cover;border-radius:12px;border:1px solid var(--line);display:flex;align-items:center;justify-content:center}.shots button{min-height:44px;padding:4px 10px;font-size:15px;margin-top:4px}
.state{position:fixed;left:0;right:0;bottom:0;background:var(--card);border-top:1px solid var(--line);padding:10px 16px;text-align:center;font-size:15px}.two{display:grid;grid-template-columns:1fr 1fr;gap:12px}.two h3{font-size:14px;margin:0;color:var(--muted)}
table{width:100%;border-collapse:collapse}td,th{padding:10px 6px;border-top:1px solid var(--line);text-align:left;vertical-align:top}.link{font-family:ui-monospace,monospace;font-size:15px;user-select:all;border:1px solid var(--line);border-radius:12px;padding:12px;display:block}
.sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%)}</style></head><body><main>`

func questionnaireTemplate(title, body string) *template.Template {
	return template.Must(template.New("q").Funcs(template.FuncMap{"add": func(a, b int) int { return a + b }}).Parse(
		`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>` + title + ` · AumKeeper</title>` +
			questionnaireStyle + body + `</main></body></html>`))
}

var questionMessageTmpl = questionnaireTemplate("Setup questions", `<h1>Setup questions</h1><div class="card"><p role="alert">{{ . }}</p></div>`)

var questionsTmpl = questionnaireTemplate("Setup questions", `
<h1>Let's finish {{ .Q.Business }}</h1>
{{ if .Sent }}<div class="card" role="status"><h2>{{ if .JustSent }}Thank you, we have your answers{{ else }}You've sent your answers{{ end }}</h2><p class="note">AumKeeper gets your store ready. Your live store hasn't changed yet: you approve that after signing in. You can still change an answer below.</p></div>
{{ else }}<p>A few questions so AumKeeper can finish your store. What we already know is filled in: correct it if it's wrong. Skip anything you're not sure of.</p>{{ end }}
<p class="note">No sign-up needed. Answers save as you go, so you can stop and come back with the same link until {{ .Until }}. They go to AumKeeper, to set up your store. Anyone with this link can see and change them, so keep it private.</p>
{{ if .Problems }}<div class="card" role="alert"><p class="err">Your answers are saved. Fix the marked question{{ if ne .Problems 1 }}s{{ end }}, then send.</p></div>{{ end }}
<form id="questions" method="post" action="/questions?t={{ .T }}" data-save="/questions/save?t={{ .T }}"></form>
{{ $t := .T }}{{ $all := len .Rows }}
{{ range .Rows }}<section class="card" id="q-{{ .Key }}">
<h2 id="h-{{ .Key }}"><span class="note">{{ .N }} of {{ $all }}</span><br>{{ .Title }}</h2>{{ with .Help }}<p class="note">{{ . }}</p>{{ end }}
{{ if eq .Kind "text" }}<input form="questions" name="{{ .Key }}" value="{{ .Value }}" maxlength="{{ .Max }}" aria-labelledby="h-{{ .Key }}">
{{ else if eq .Kind "phone" }}<input form="questions" type="tel" name="{{ .Key }}" value="{{ .Value }}" maxlength="{{ .Max }}" autocomplete="tel" aria-labelledby="h-{{ .Key }}">
{{ else if eq .Kind "number" }}<input form="questions" name="{{ .Key }}" value="{{ .Value }}" inputmode="numeric" maxlength="3" aria-labelledby="h-{{ .Key }}">
{{ else if eq .Kind "long" }}<textarea form="questions" name="{{ .Key }}" maxlength="{{ .Max }}" aria-labelledby="h-{{ .Key }}">{{ .Value }}</textarea>
{{ else if eq .Kind "hours" }}{{ if .HoursNow }}<p>Now: {{ range $i, $l := .HoursNow }}{{ if $i }}; {{ end }}{{ $l }}{{ end }}</p><p class="note">Some days open twice. If this is wrong, tell us in the last question.</p>
{{ else }}{{ range .Days }}<div class="day"><span>{{ .Name }}</span><input form="questions" type="time" name="opens-{{ .Weekday }}" value="{{ .Opens }}" aria-label="{{ .Name }} opens"><input form="questions" type="time" name="closes-{{ .Weekday }}" value="{{ .Closes }}" aria-label="{{ .Name }} closes"></div>{{ end }}{{ end }}
{{ else if eq .Kind "files" }}<div class="shots">{{ range .Files }}<figure>{{ if eq .ContentType "application/pdf" }}<span class="pdf">PDF</span>{{ else }}<img src="/questions/files/{{ .ID }}?t={{ $t }}" alt="Your photo" loading="lazy">{{ end }}<form method="post" action="/questions/files/{{ .ID }}/remove?t={{ $t }}"><button class="plain">Remove</button></form></figure>{{ end }}</div>
<form class="upload" method="post" enctype="multipart/form-data" action="/questions/files?t={{ $t }}"><input type="hidden" name="question" value="{{ .Key }}"><label class="sr" for="f-{{ .Key }}">Choose files</label><input id="f-{{ .Key }}" type="file" name="file" multiple accept="image/jpeg,image/png,image/webp,application/pdf"><p style="margin:10px 0 0"><button class="plain">Add</button></p></form>{{ end }}
{{ if .Tick }}<label class="tick"><input form="questions" type="checkbox" name="{{ .Key }}-ok" value="1"{{ if .Ticked }} checked{{ end }}><span>{{ .Tick }}</span></label>{{ end }}
{{ if .Known }}<p class="known">✓ This is what your store shows now</p>{{ end }}
{{ with .Error }}<p class="err" role="alert">{{ . }}</p>{{ end }}</section>{{ end }}
<button class="big" form="questions" type="submit">{{ if .Sent }}Send changes{{ else }}Send my answers{{ end }}</button>
<p class="state" id="state" role="status" hidden></p><script src="/static/js/questionnaire.js?v=1" defer></script>`)

var setupAnswersTmpl = questionnaireTemplate("Setup answers", `
<p><a href="/dashboard">Back to dashboard</a></p><h1>Your setup answers</h1>
{{ with .Problem }}<div class="card" role="alert"><p class="err">{{ . }}</p></div>{{ end }}
{{ if .Applied }}<div class="card" role="status"><h2>{{ if .Done }}Done. Your store is up to date{{ else }}These answers are in use{{ end }}</h2><p class="note">What's next:</p>
<p><a class="btn" href="/products/import">Add your menu</a></p><p><a class="btn plain" href="/online-store/products">Choose what to sell online</a></p><p><a class="btn plain" href="/online-store">Check your store</a></p></div>
{{ else }}<section class="card"><h2>What changes in your store</h2>
{{ if .Changes }}<p class="note">Customers see these as soon as you use them.</p>
{{ range .Changes }}<div style="border-top:1px solid var(--line);padding:12px 0"><strong>{{ .Title }}</strong><div class="two"><div><h3>Now</h3>{{ range .Now }}{{ . }}<br>{{ else }}<span class="note">Nothing yet</span>{{ end }}</div><div><h3>Your answer</h3>{{ range .New }}{{ . }}<br>{{ end }}</div></div></div>{{ end }}
{{ else }}<p class="note">Your store already matches your answers.</p>{{ end }}
{{ if .Exists }}<form method="post" action="/setup-answers"><input type="hidden" name="revision" value="{{ .Q.Revision }}"><input type="hidden" name="shown" value="{{ .Shown }}"><button class="big">{{ if .Changes }}Use these answers{{ else }}Mark as done{{ end }}</button></form>
{{ else }}<p><a class="btn" href="/online-store">Set up your online store first</a></p>{{ end }}</section>{{ end }}
<section class="card"><h2>Everything you told us</h2>{{ template "answers" . }}</section>
{{ define "answers" }}{{ $files := .Files }}{{ range .Rows }}<div style="border-top:1px solid var(--line);padding:12px 0"><strong>{{ .N }}. {{ .Title }}</strong>
{{ if eq .Kind "files" }}{{ if .Files }}<div class="shots">{{ range .Files }}<figure>{{ if eq .ContentType "application/pdf" }}<a class="pdf" href="{{ $files }}{{ .ID }}">PDF</a>{{ else }}<a href="{{ $files }}{{ .ID }}"><img src="{{ $files }}{{ .ID }}" alt="Photo {{ .ID }}" loading="lazy"></a>{{ end }}</figure>{{ end }}</div>{{ else }}<p class="note">No photos</p>{{ end }}{{ if .Tick }}<p class="note">{{ if .Ticked }}✓ {{ .Tick }}{{ else }}Not confirmed: {{ .Tick }}{{ end }}</p>{{ end }}
{{ else if eq .Kind "hours" }}{{ range .HoursText }}<br>{{ . }}{{ else }}<p class="note">No answer</p>{{ end }}
{{ else if .Value }}<p style="white-space:pre-line;margin:4px 0 0">{{ .Value }}</p>{{ else }}<p class="note">No answer</p>{{ end }}</div>{{ end }}{{ end }}`)

var adminAnswersTmpl = template.Must(template.Must(setupAnswersTmpl.Clone()).New("admin").Parse(
	`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Setup answers · AumKeeper</title>` + questionnaireStyle + `
<p><a href="/admin/questionnaires">All questionnaires</a></p><h1>{{ .Q.Business }}</h1>
<p class="note">{{ if .Q.AppliedAt }}The owner applied these{{ else if .Q.SubmittedAt }}Sent by the owner {{ .Q.SubmittedAt.Format "2 Jan 15:04" }} UTC. Not applied yet: the owner does that at /setup-answers{{ else }}Not sent yet. These answers may still change{{ end }}.</p>
<section class="card">{{ template "answers" . }}</section></main></body></html>`))

var adminQuestionnairesTmpl = questionnaireTemplate("Questionnaires", `
<p><a href="/admin">Back to admin</a></p><h1>Owner questionnaires</h1>
{{ if .Link }}<div class="card" role="status"><h2>Send this link to the owner yourself</h2><p class="note">It is shown once and works for 30 days. AumKeeper doesn't send it. Whoever has it can read and change the answers.</p><code class="link">{{ .Link }}</code></div>{{ end }}
<section class="card"><h2>Make a link</h2><p class="note">For a business with an unfinished questionnaire, this replaces the old link and keeps the answers.</p>
<form method="post" action="/admin/questionnaires"><label for="business">Business</label><select id="business" name="business" required><option value="">Choose</option>{{ $c := .Chosen }}{{ range .Businesses }}<option value="{{ .WorkspaceID }}"{{ if eq (print .WorkspaceID) $c }} selected{{ end }}>{{ .Business }} (no. {{ .WorkspaceID }})</option>{{ end }}</select><p style="margin:12px 0 0"><button>Make link</button></p></form></section>
<section class="card"><h2>Questionnaires</h2>{{ $now := .Now }}{{ if .Rows }}<table>{{ range .Rows }}<tr><td><a href="/admin/questionnaires/{{ .ID }}">{{ .Business }}</a><div class="note">{{ if .AppliedAt }}Applied by the owner{{ else if .SubmittedAt }}Sent {{ .SubmittedAt.Format "2 Jan 15:04" }} UTC{{ if not .NotifiedAt }} · email not sent yet{{ end }}{{ else if .Revoked }}Link stopped{{ else if not (.ExpiresAt.After $now) }}Link expired{{ else if .OpenedAt }}Opened{{ else }}Not opened{{ end }}</div></td>
<td>{{ if and (not .AppliedAt) (not .Revoked) (.ExpiresAt.After $now) }}<form method="post" action="/admin/questionnaires/{{ .ID }}/revoke"><button class="plain">Stop link</button></form>{{ end }}</td></tr>{{ end }}</table>{{ else }}<p class="note">None yet.</p>{{ end }}</section>`)
