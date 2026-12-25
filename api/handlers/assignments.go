package handlers

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
)

// assignmentNotices are the only messages the assignment pages show after an
// action; the redirect carries a key, never text (as influencerNotices).
var assignmentNotices = map[string]string{
	"created":   "Saved. If this person is registered as an Aum Influencer with that email, the assignment is waiting for them. AumKeeper sends no email, so tell them to sign in and open aumkeeper.com/influencer/assignments.",
	"ended":     "Ended. Any access it gave stopped at once.",
	"confirmed": "Confirmed.",
	"disputed":  "Dispute recorded. It stays in the record.",
	"rated":     "Thank you. Your rating is recorded.",
	"accepted":  "Accepted. The assignment has started.",
	"declined":  "Declined. The owner can see that you said no.",
	"delivered": "Recorded as delivered. The owner can now confirm it.",
	"left":      "You left the assignment. Any access it gave stopped at once.",
	"stale":     "This page had changed since you opened it, or the form was sent twice. Nothing more was saved. Check below.",
	"closed":    "That is no longer open. Nothing was saved.",
	"error":     "Could not save just now. Nothing was changed.",
}

// assignmentsPerHour bounds how many assignments one person can create, so
// the form is no way to send unwanted messages to strangers.
const assignmentsPerHour = 20

// toolLabels say what each grantable tool lets an influencer do. A tool
// without a label shows its name.
var toolLabels = map[string]string{
	aum.ToolRecordSale:      "Prepare a sale as a draft. You or your team confirm it before it counts.",
	aum.ToolSaleDraftStatus: "See whether a sale draft they prepared was confirmed.",
}

func toolLabel(name string) string {
	if l, ok := toolLabels[name]; ok {
		return l
	}
	return name
}

// AssignmentsHandler is the business's side of Aum Influencer assignments
// (#1212, #1213). Owners do everything; admins see the page and confirm or
// dispute delivered work; everyone else gets 404. The service checks the
// role again in the database.
//
//	GET  /assignments                               list, and the form
//	POST /assignments                               create
//	POST /assignments/{id}/{action}                 end, rate
//	POST /assignments/{id}/deliverables/{n}/{action} confirm, dispute
type AssignmentsHandler struct {
	Assignments *aum.Assignments
	Location    *time.Location
	create      *RateLimiter
}

// NewAssignmentsHandler serves the business side of a.
func NewAssignmentsHandler(a *aum.Assignments, loc *time.Location) *AssignmentsHandler {
	return &AssignmentsHandler{Assignments: a, Location: loc, create: NewRateLimiter(assignmentsPerHour, time.Hour)}
}

type assignmentView struct {
	aum.Assignment
	Now    time.Time
	Loc    *time.Location
	Owner  bool
	Status string
}

func (v assignmentView) Day(t *time.Time) string { return t.In(v.Loc).Format("2 Jan 2006") }
func (v assignmentView) At(t time.Time) string   { return t.In(v.Loc).Format("2 Jan 2006, 15:04") }
func (v assignmentView) Intact() bool            { return aum.VerifyLedger(v.Assignment) == nil }

// StatusLabel says how it stands, the same for an email nobody registered
// as for one still waiting.
func (v assignmentView) StatusLabel() string {
	switch v.Status {
	case aum.AssignmentInvited:
		return "Waiting for an answer"
	case aum.AssignmentActive:
		return "Active"
	case aum.AssignmentDeclined:
		return "Declined"
	case aum.AssignmentExpired:
		if v.AcceptedAt == nil {
			return "No answer before the end date"
		}
		return "Over: the end date passed"
	}
	return "Ended"
}

func viewAssignments(list []aum.Assignment, now time.Time, loc *time.Location, owner bool) []assignmentView {
	out := make([]assignmentView, len(list))
	for i, a := range list {
		out[i] = assignmentView{Assignment: a, Now: now, Loc: loc, Owner: owner, Status: a.State(now)}
	}
	return out
}

func (h *AssignmentsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() || acct.User.ID <= 0 || (acct.Role != domain.RoleOwner && acct.Role != domain.RoleAdmin) {
		http.NotFound(w, r)
		return
	}
	actor := aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role}
	owner := acct.Role == domain.RoleOwner
	loc := config.BusinessLocation(r.Context(), h.Location)
	if r.Method == http.MethodGet {
		h.page(w, r, actor, owner, http.StatusOK, assignmentForm{}, assignmentDraft{})
		return
	}
	if !assignmentPost(w, r) {
		return
	}
	ctx, f := r.Context(), r.PostForm
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	n := r.PathValue("n") // set only on the deliverables route
	item, _ := strconv.Atoi(n)
	seen, serr := strconv.Atoi(f.Get("seen"))
	if serr != nil {
		seen = -1
	}
	var err error
	var done string
	switch action := r.PathValue("action"); {
	case r.URL.Path == "/assignments":
		if !owner {
			http.NotFound(w, r)
			return
		}
		// Whatever goes wrong, the form comes back with what was typed.
		again := func(status int, msg string) {
			h.page(w, r, actor, owner, status, assignmentForm{Error: msg, Email: f.Get("email"), Title: f.Get("title"),
				Scope: f.Get("scope"), Deliverables: f.Get("deliverables"), EndsOn: f.Get("ends_on"), Tools: f["tool"]}, assignmentDraft{})
		}
		if !h.create.Allow("u" + strconv.Itoa(acct.User.ID)) {
			again(http.StatusTooManyRequests, "Too many assignments in a short time. Wait a while and try again.")
			return
		}
		day, _ := time.Parse(time.DateOnly, f.Get("ends_on"))
		err, done = h.Assignments.Create(ctx, actor, aum.AssignmentInput{
			Key: f.Get("key"), Email: f.Get("email"), Title: f.Get("title"), Scope: f.Get("scope"),
			Deliverables: strings.Split(f.Get("deliverables"), "\n"), Tools: f["tool"], EndsOn: day, Location: loc,
			Consent: f.Get("consent") == "yes",
		}), "created"
		if msg := aum.AssignmentProblem(err); msg != "" {
			again(http.StatusUnprocessableEntity, msg)
			return
		}
		if err != nil && !errors.Is(err, aum.ErrDenied) {
			log.Println("❌ assignment create:", err)
			again(http.StatusServiceUnavailable, "Could not save just now.")
			return
		}
	case n == "" && action == "end":
		err, done = h.Assignments.End(ctx, actor, id), "ended"
	case n == "" && action == "rate":
		rating, _ := strconv.Atoi(f.Get("rating"))
		err, done = h.Assignments.Rate(ctx, actor, id, rating, seen), "rated"
	case n != "" && action == "confirm":
		err, done = h.Assignments.Review(ctx, actor, id, item, true, "", seen), "confirmed"
	case n != "" && action == "dispute":
		err, done = h.Assignments.Review(ctx, actor, id, item, false, f.Get("reason"), seen), "disputed"
	default:
		http.NotFound(w, r)
		return
	}
	if msg, status := assignmentAgain(err); msg != "" {
		h.page(w, r, actor, owner, status, assignmentForm{}, assignmentDraft{ID: id, Item: item, Text: f.Get("reason"), Error: msg})
		return
	}
	assignmentDone(w, r, "/assignments", done, err)
}

// assignmentDraft is a note or a dispute that was not saved, shown again in
// its own box with why.
type assignmentDraft struct {
	ID    int64
	Item  int
	Text  string
	Error string
}

// For returns the unsaved text for item of assignment id, unless saved (the
// same form sent twice) already holds it.
func (d assignmentDraft) For(id int64, item int, saved string) string {
	if d.ID != id || d.Item != item || strings.TrimSpace(strings.ReplaceAll(d.Text, "\r\n", "\n")) == saved {
		return ""
	}
	return d.Text
}

// assignmentAgain says why a note or decision was not saved when the person
// can correct it or send it again.
func assignmentAgain(err error) (msg string, status int) {
	if msg := aum.AssignmentProblem(err); msg != "" {
		return msg + " Nothing was saved.", http.StatusUnprocessableEntity
	}
	if errors.Is(err, aum.ErrAssignmentStale) {
		return assignmentNotices["stale"], http.StatusConflict
	}
	return "", 0
}

// assignmentForm keeps what the owner typed when the form comes back.
type assignmentForm struct {
	Error, Email, Title, Scope, Deliverables, EndsOn string
	Tools                                            []string
}

func (h *AssignmentsHandler) page(w http.ResponseWriter, r *http.Request, actor aum.Actor, owner bool, status int, form assignmentForm, draft assignmentDraft) {
	list, err := h.Assignments.List(r.Context(), actor)
	if errors.Is(err, aum.ErrDenied) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ assignments:", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	now := time.Now()
	loc := config.BusinessLocation(r.Context(), h.Location)
	if loc == nil {
		loc = time.UTC
	}
	type choice struct {
		Name, Label string
		On          bool
	}
	var tools []choice
	for _, n := range h.Assignments.Grantable() {
		c := choice{Name: n, Label: toolLabel(n)}
		for _, t := range form.Tools {
			c.On = c.On || t == n
		}
		tools = append(tools, c)
	}
	acct, _ := AccountFrom(r.Context())
	prospectPageStatus(w, status, assignmentsTmpl, map[string]any{
		"Rows": viewAssignments(list, now, loc, owner), "Owner": owner, "Name": acct.Workspace.Name, "Msg": assignmentNotices[r.URL.Query().Get("done")],
		"Form": form, "Draft": draft, "Tools": tools, "Key": newFormToken(),
		"Min": now.In(loc).Format(time.DateOnly), "Max": now.In(loc).AddDate(0, 0, aum.MaxAssignmentDays-1).Format(time.DateOnly),
	})
}

// InfluencerAssignmentsHandler is the influencer's side: the signed-in
// person's own invitations and work, with or without a business of their
// own.
//
//	GET  /influencer/assignments
//	POST /influencer/assignments/{id}/{action}                  accept, decline, leave
//	POST /influencer/assignments/{id}/deliverables/{n}/deliver
type InfluencerAssignmentsHandler struct{ Assignments *aum.Assignments }

func (h *InfluencerAssignmentsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.User.ID <= 0 || acct.IsStore() {
		http.NotFound(w, r)
		return
	}
	ctx, uid := r.Context(), acct.User.ID
	if r.Method == http.MethodGet {
		h.page(w, r, uid, http.StatusOK, assignmentDraft{})
		return
	}
	if !assignmentPost(w, r) {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var err error
	var done string
	n := r.PathValue("n") // set only on the deliverables route
	item, _ := strconv.Atoi(n)
	switch action := r.PathValue("action"); {
	case n == "" && action == "accept":
		err, done = h.Assignments.Accept(ctx, uid, id, r.PostForm.Get("terms"), r.PostForm.Get("agree") == "yes"), "accepted"
	case n == "" && action == "decline":
		err, done = h.Assignments.Decline(ctx, uid, id), "declined"
	case n == "" && action == "leave":
		err, done = h.Assignments.Leave(ctx, uid, id), "left"
	case n != "" && action == "deliver":
		seen, serr := strconv.Atoi(r.PostForm.Get("seen"))
		if serr != nil {
			seen = -1
		}
		err, done = h.Assignments.Deliver(ctx, uid, id, item, r.PostForm.Get("note"), seen), "delivered"
	default:
		http.NotFound(w, r)
		return
	}
	if msg, status := assignmentAgain(err); msg != "" {
		h.page(w, r, uid, status, assignmentDraft{ID: id, Item: item, Text: r.PostForm.Get("note"), Error: msg})
		return
	}
	assignmentDone(w, r, "/influencer/assignments", done, err)
}

func (h *InfluencerAssignmentsHandler) page(w http.ResponseWriter, r *http.Request, uid, status int, draft assignmentDraft) {
	list, err := h.Assignments.Mine(r.Context(), uid)
	if err != nil {
		log.Println("❌ influencer assignments:", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	loc := config.BusinessLocation(r.Context(), time.UTC)
	if loc == nil {
		loc = time.UTC
	}
	prospectPageStatus(w, status, influencerAssignmentsTmpl, map[string]any{
		"Rows": viewAssignments(list, time.Now(), loc, false), "Draft": draft, "MaxInvitations": aum.MaxInvitationsShown, "Msg": assignmentNotices[r.URL.Query().Get("done")],
		"Terms": domain.AssignmentTerms, "TermsVersion": domain.AssignmentTermsVersion, "TermsNotice": domain.AssignmentTermsNotice,
	})
}

// assignmentPost refuses a cross-site or oversized form. The size leaves
// room for the longest text the page allows in a script such as Devanagari,
// where one letter is nine bytes in a form.
func assignmentPost(w http.ResponseWriter, r *http.Request) bool {
	if !httpsec.IsSameOrigin(r) {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return false
	}
	return true
}

func assignmentDone(w http.ResponseWriter, r *http.Request, page, done string, err error) {
	switch {
	case err == nil:
	case errors.Is(err, aum.ErrNotFound), errors.Is(err, aum.ErrDenied):
		http.NotFound(w, r)
		return
	case errors.Is(err, aum.ErrAssignmentClosed):
		done = "closed"
	default:
		log.Println("❌ assignment:", err)
		done = "error"
	}
	http.Redirect(w, r, page+"?done="+done, http.StatusSeeOther)
}

// assignmentHead is the shared head with room for this page's controls:
// every one is at least 44px tall.
func assignmentHead(title string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>` + title + `</title>` +
		strings.Replace(prospectStyle, "</style>", `textarea,select{font:inherit;width:100%;box-sizing:border-box;min-height:44px;padding:.5rem}section{border:1px solid #9ca3af;border-radius:12px;padding:1rem;margin:1rem 0;overflow-wrap:anywhere}section h2,section h3{margin:.25rem 0}.pre{white-space:pre-wrap}summary{min-height:44px;display:flex;align-items:center;cursor:pointer;color:#1e3a8a}.check{display:flex;gap:.6rem;align-items:center;min-height:44px}.check input{width:24px;min-height:24px;height:24px;flex:none}.back{display:inline-flex;align-items:center;min-height:44px}button.stop{background:#b91c1c}.alert{color:#b91c1c;font-weight:600}@media(prefers-color-scheme:dark){summary{color:#9db4ff}.alert{color:#fca5a5}}</style>`, 1)
}

var assignmentFuncs = template.FuncMap{
	"tool": toolLabel,
	"days": func(n *int) string {
		switch *n {
		case 0:
			return "less than a day"
		case 1:
			return "1 day"
		}
		return strconv.Itoa(*n) + " days"
	},
	"entry": func(kind string) string {
		return map[string]string{aum.EntryAccepted: "Accepted", aum.EntryDelivered: "Delivered", aum.EntryConfirmed: "Confirmed",
			aum.EntryDisputed: "Disputed", aum.EntryEnded: "Ended", aum.EntryRated: "Rated"}[kind]
	},
}

var assignmentsTmpl = template.Must(template.New("assignments").Funcs(assignmentFuncs).Parse(assignmentHead("Aum Influencer assignments") + `
<a class="back" href="/dashboard">Back to dashboard</a>
<h1>Aum Influencer assignments</h1>
<p>Ask a professional you already know, such as your accountant or consultant, to do named work for {{.Name}}. Nothing starts until they accept and agree to keep your information private. You can end it at any time.</p>
{{if .Msg}}<p role="status"><strong>{{.Msg}}</strong></p>{{end}}{{with .Draft.Error}}<p class="alert" role="alert">{{.}}</p>{{end}}
{{range .Rows}}{{$a := .}}{{$open := or (eq .Status "invited") (eq .Status "active")}}<section aria-labelledby="a{{.ID}}"><h2 id="a{{.ID}}">{{.Title}}</h2>
<p><strong>{{.StatusLabel}}</strong> · {{.InvitedEmail}} · last day {{.EndsOn.Format "2 Jan 2006"}}{{if .EndedAt}} · ended {{.Day .EndedAt}}{{if eq .EndedBy "owner"}} by the owner{{else}} by the influencer{{end}}{{end}}</p>
{{if and .Owner $open}}<form method="post" action="/assignments/{{.ID}}/end"><button class="stop">{{if eq .Status "invited"}}Cancel this assignment{{else}}End now{{end}}</button></form>{{end}}
{{if .AcceptedAt}}{{if not .Intact}}<p class="alert" role="alert">This record does not match its own checks. Someone may have changed it. Contact support@aumkeeper.com.</p>{{end}}
<h3>Deliverables</h3><ol>{{range .Items}}<li><strong>{{.Title}}</strong><br>
{{if not .State}}Not delivered yet.{{else}}{{entry .State}}.{{if and .Disputed (ne .State "disputed")}} Disputed before.{{end}}
{{if .Note}}<br><span class="note">Their note, {{$a.Day .DeliveredAt}}:</span> <span class="pre">{{.Note}}</span>{{end}}{{if .Reason}}<br><span class="note">Your dispute:</span> <span class="pre">{{.Reason}}</span>{{end}}
{{if ne .State "confirmed"}}<form method="post" action="/assignments/{{$a.ID}}/deliverables/{{.No}}/confirm"><input type="hidden" name="seen" value="{{$a.Seen}}"><button>Confirm</button></form>{{end}}
{{if ne .State "disputed"}}{{$typed := $.Draft.For $a.ID .No .Reason}}<details{{if $typed}} open{{end}}><summary>Dispute this</summary><form method="post" action="/assignments/{{$a.ID}}/deliverables/{{.No}}/dispute"><input type="hidden" name="seen" value="{{$a.Seen}}">
<label>What is wrong?<textarea name="reason" required maxlength="1000" rows="3">{{$typed}}</textarea></label><button>Record dispute</button></form></details>{{end}}{{end}}</li>{{end}}</ol>
{{with .Facts}}<h3>What was measured</h3><p>{{.Delivered}} of {{.Agreed}} delivered · {{.Confirmed}} confirmed · {{.Disputed}} disputed at any time{{with .DaysToDeliver}} · all delivered after {{days .}}{{end}} · {{.ToolRuns}} Aum tool {{if eq .ToolRuns 1}}run{{else}}runs{{end}}</p>{{end}}
{{if .Rating}}<p>Your satisfaction: {{.Rating}} of 5.</p>{{else if and .Owner (not $open)}}<form method="post" action="/assignments/{{.ID}}/rate"><input type="hidden" name="seen" value="{{.Seen}}"><label>How satisfied are you? You can answer once.<select name="rating" required><option value="">Choose</option><option value="5">5, very satisfied</option><option value="4">4</option><option value="3">3</option><option value="2">2</option><option value="1">1, not satisfied</option></select></label><button>Save rating</button></form>{{end}}{{end}}
<details><summary>Details and full record</summary><p class="pre">{{.Scope}}</p>
{{if not .AcceptedAt}}<ol>{{range .Deliverables}}<li>{{.}}</li>{{end}}</ol>{{end}}
<p>Permissions: {{range .Tools}}{{tool .}} {{else}}none. They see nothing inside AumKeeper.{{end}}</p>
<ul>{{range .Entries}}<li>{{$a.At .At}} · {{entry .Kind}}{{if .Deliverable}} item {{.Deliverable}}{{end}}{{if .Rating}} {{.Rating}} of 5{{end}} · {{if eq .Side "business"}}business{{else}}influencer{{end}}{{if .Note}}: <span class="pre">{{.Note}}</span>{{end}}</li>{{end}}</ul></details>
</section>{{else}}<p>No assignments yet.</p>{{end}}
{{if .Owner}}<h2 id="new">New assignment</h2>{{with .Form.Error}}<p class="alert" role="alert">{{.}} Nothing was saved.</p>{{end}}
<form method="post" action="/assignments"><input type="hidden" name="key" value="{{.Key}}">
<label>Their email<input type="email" name="email" required maxlength="254" autocomplete="off" value="{{.Form.Email}}"></label>
<p class="note">They must be registered as an Aum Influencer with this exact email. For their privacy, we don't tell you whether they are.</p>
<label>Title<input name="title" required maxlength="120" value="{{.Form.Title}}" placeholder="December books"></label>
<label>What you want done<textarea name="scope" required maxlength="2000" rows="4">{{.Form.Scope}}</textarea></label>
<label>Deliverables, one per line (up to 10)<textarea name="deliverables" required maxlength="1700" rows="3">{{.Form.Deliverables}}</textarea></label>
<p class="note">They can read the title, the work and the deliverables before they accept. Leave out anything private.</p>
<label>Last day (at most 30 days, counting today)<input type="date" name="ends_on" required min="{{.Min}}" max="{{.Max}}" value="{{.Form.EndsOn}}"></label>
{{if .Tools}}<fieldset><legend>Permissions (optional)</legend>{{range .Tools}}<label class="check"><input type="checkbox" name="tool" value="{{.Name}}"{{if .On}} checked{{end}}><span>{{.Label}}</span></label>{{end}}
<p class="note">Leave these off if they don't need them. AumKeeper has no page where an influencer can use these permissions yet, so today they give nothing to open.</p></fieldset>{{end}}
<label class="check"><input type="checkbox" name="consent" value="yes" required><span>I agree to give this person the permissions I ticked, from when they accept until the last day or until I end it.</span></label>
<button>Create assignment</button></form>{{end}}</body></html>`))

var influencerAssignmentsTmpl = template.Must(template.New("influencer-assignments").Funcs(assignmentFuncs).Parse(assignmentHead("My assignments") + `
<a class="back" href="/influencer">Back to my registration</a>
<h1>My assignments</h1>
<p class="note">Work that business owners asked you to do. AumKeeper does not check the business or the request. Never send anyone your password or bank details. You see up to {{.MaxInvitations}} open invitations from one business at a time.</p>
{{if .Msg}}<p role="status"><strong>{{.Msg}}</strong></p>{{end}}{{with .Draft.Error}}<p class="alert" role="alert">{{.}}</p>{{end}}
{{range .Rows}}{{$a := .}}<section aria-labelledby="a{{.ID}}"><h2 id="a{{.ID}}">{{.Title}}</h2>
{{if eq .Status "invited"}}<p><strong>{{.Business}}</strong> asks you to do this by {{.EndsOn.Format "2 Jan 2006"}}.</p>
<p class="pre">{{.Scope}}</p><h3>Deliverables</h3><ol>{{range .Deliverables}}<li>{{.}}</li>{{end}}</ol>
{{if .Tools}}<p>The owner also gives you permission to:</p><ul>{{range .Tools}}<li>{{if eq . "record_sale"}}Prepare a sale as a draft for the business to confirm.{{else if eq . "sale_draft_status"}}See whether a sale draft you prepared was confirmed.{{else}}{{tool .}}{{end}}</li>{{end}}</ul>{{end}}
<h3>Keeping it private</h3><p class="note">{{$.TermsNotice}} Version {{$.TermsVersion}}.</p><ul>{{range $.Terms}}<li>{{.}}</li>{{end}}</ul>
<form method="post" action="/influencer/assignments/{{.ID}}/accept"><input type="hidden" name="terms" value="{{$.TermsVersion}}">
<label class="check"><input type="checkbox" name="agree" value="yes" required><span>I agree to these terms.</span></label><button>Accept</button></form>
<form method="post" action="/influencer/assignments/{{.ID}}/decline"><button class="stop">Decline</button></form>
{{else if eq .Status "active"}}<p>For <strong>{{.Business}}</strong> · last day {{.EndsOn.Format "2 Jan 2006"}} · you accepted on {{.Day .AcceptedAt}} (terms {{.TermsVersion}})</p>
<p class="pre">{{.Scope}}</p><h3>Deliverables</h3><ol>{{range .Items}}<li><strong>{{.Title}}</strong><br>
{{if not .State}}Not delivered yet.{{else if eq .State "delivered"}}Delivered. Waiting for the owner.{{else if eq .State "disputed"}}Disputed: <span class="pre">{{.Reason}}</span>{{else}}Confirmed by the business.{{end}}
{{if .Note}}<br><span class="note">Your note:</span> <span class="pre">{{.Note}}</span>{{end}}
{{if ne .State "confirmed"}}{{$typed := $.Draft.For $a.ID .No .Note}}{{if .State}}<details{{if $typed}} open{{end}}><summary>{{if eq .State "disputed"}}Deliver again{{else}}Correct my note{{end}}</summary>{{end}}
<form method="post" action="/influencer/assignments/{{$a.ID}}/deliverables/{{.No}}/deliver"><input type="hidden" name="seen" value="{{$a.Seen}}">
<label>What you delivered<textarea name="note" required maxlength="1000" rows="3">{{$typed}}</textarea></label>
<p class="note">Don't write customers' or staff's names, phone numbers or other personal details. Notes can't be changed or removed later.</p>
<button>Mark as delivered</button></form>{{if .State}}</details>{{end}}{{end}}</li>{{end}}</ol>
<details><summary>Leave this assignment</summary><form method="post" action="/influencer/assignments/{{.ID}}/leave"><p>It ends now for both of you and can't be restarted.</p><button class="stop">Leave now</button></form></details>
{{else}}<p><strong>{{.StatusLabel}}</strong>{{if .AcceptedAt}} · accepted {{.Day .AcceptedAt}}{{end}} · last day {{.EndsOn.Format "2 Jan 2006"}}{{if .EndedAt}} · ended {{.Day .EndedAt}}{{end}}</p>
{{if .Entries}}<p>Your notes:</p><ul>{{range .Entries}}<li>Item {{.Deliverable}}, {{$a.At .At}}: <span class="pre">{{.Note}}</span></li>{{end}}</ul>{{end}}{{end}}
</section>{{else}}<p>No assignments. When an owner who knows your email creates one, it shows here while you are registered.</p>{{end}}
</body></html>`))
