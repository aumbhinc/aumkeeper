package handlers

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// PlanHandoffCookie carries a business plan's stage, idea and task names
// through sign-in (#413). It holds no numbers and no account details, it
// is not readable by scripts, and it ends after an hour.
const PlanHandoffCookie = "aum_plan_tasks"

const planHandoffMaxAge = 3600

type planHandoff struct {
	Stage string   `json:"s"`
	Idea  string   `json:"i"`
	Keys  []string `json:"k"`
}

var planStageLabels = map[string]string{
	StageIdea:      "Just an idea",
	StageLaunching: "Getting ready to open",
	StageExisting:  "Already open for business",
}

// cleanPlanHandoff checks a handoff against the known checks. Only keys
// the stage can show are kept, once each, at most three.
func cleanPlanHandoff(h planHandoff) (planHandoff, bool) {
	h.Idea = strings.Join(strings.Fields(h.Idea), " ")
	if h.Stage == "" {
		h.Stage = StageIdea
	}
	if !validPlanStage(h.Stage) || h.Idea == "" || utf8.RuneCountInString(h.Idea) > 200 || len(h.Keys) == 0 || len(h.Keys) > 3 {
		return planHandoff{}, false
	}
	seen := map[string]bool{}
	for _, k := range h.Keys {
		if _, ok := planStepByKey(k, h.Stage); !ok || seen[k] {
			return planHandoff{}, false
		}
		seen[k] = true
	}
	return h, true
}

func planHandoffFromCookie(r *http.Request) (planHandoff, bool) {
	c, err := r.Cookie(PlanHandoffCookie)
	if err != nil || len(c.Value) > 2048 {
		return planHandoff{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	var h planHandoff
	if err != nil || json.Unmarshal(raw, &h) != nil {
		return planHandoff{}, false
	}
	return cleanPlanHandoff(h)
}

func hasPlanHandoff(r *http.Request) bool {
	_, ok := planHandoffFromCookie(r)
	return ok
}

func planCookieSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func clearPlanHandoff(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: PlanHandoffCookie, Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: planCookieSecure(r), SameSite: http.SameSiteLaxMode})
}

// afterSignIn is where someone who just signed in, or just made their
// workspace, goes: to the plan waiting for their confirmation if there is
// one and they own a workspace, otherwise to the usual place.
func afterSignIn(r *http.Request, dest, role string) string {
	// Only the owner can confirm, and a plan left in a shared browser is
	// not shown to anyone else.
	if dest == "/dashboard" && role == domain.RoleOwner && hasPlanHandoff(r) {
		return PlanTasksPath
	}
	return dest
}

// PlanTasksPath is the confirmation page.
const PlanTasksPath = "/plan-tasks"

// PlanHandoffHandler serves POST /plan-tasks/handoff from the public plan
// tool. It keeps the plan's stage, idea and task names in a short-lived
// cookie and sends the visitor to the confirmation page, which asks them
// to sign in first. It creates nothing and needs no account.
func PlanHandoffHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		h, ok := cleanPlanHandoff(planHandoff{Stage: r.PostFormValue("stage"), Idea: r.PostFormValue("idea"), Keys: r.PostForm["key"]})
		if !ok {
			http.Error(w, "Build your plan first, then save it.", http.StatusBadRequest)
			return
		}
		raw, _ := json.Marshal(h)
		w.Header().Set("Cache-Control", "no-store")
		http.SetCookie(w, &http.Cookie{Name: PlanHandoffCookie, Value: base64.RawURLEncoding.EncodeToString(raw), Path: "/",
			MaxAge: planHandoffMaxAge, HttpOnly: true, Secure: planCookieSecure(r), SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, PlanTasksPath, http.StatusSeeOther)
	})
}

// PlanTasksHandler serves the confirmation page for the plan's tasks:
//
//	GET  /plan-tasks   the tasks waiting on this device, to review
//	POST /plan-tasks   confirm: create them once in this workspace
//
// Only the workspace owner can confirm, because the tasks go to the board
// for the whole team.
type PlanTasksHandler struct {
	Renderer *render.Renderer
	Repos    *repository.Repositories
}

func NewPlanTasksHandler(r *render.Renderer, repos *repository.Repositories) *PlanTasksHandler {
	return &PlanTasksHandler{Renderer: r, Repos: repos}
}

func (h *PlanTasksHandler) render(w http.ResponseWriter, r *http.Request, status int, v render.PlanTasksView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "plan_tasks", &render.RenderData{
		Account: accountFor(r), Title: "Start your plan's tasks", Description: "Review the tasks from your business plan before they are created",
		Page: "tasks", PlanTasks: v,
	})
}

func planTaskNotes(idea string, s render.PlanNextStep) string {
	var b strings.Builder
	b.WriteString("From your business plan: " + idea + "\n\n")
	b.WriteString("Why it matters: " + s.Why + "\n")
	b.WriteString("What to do: " + s.Do + "\n")
	b.WriteString("Write down: " + s.Record + "\n")
	b.WriteString("Basis: " + string(s.Evidence) + ". This is a suggestion to check, not advice.")
	switch s.Key {
	case "pricing":
		b.WriteString("\n\nTo test a price, use Pricing checks on the Products page.")
	case "setup":
		b.WriteString("\n\nConfirm permits, tax and legal setup with your local licensing office or a qualified adviser.")
	}
	return b.String()
}

func planTasksView(ph planHandoff) render.PlanTasksView {
	v := render.PlanTasksView{Idea: ph.Idea, Stage: planStageLabels[ph.Stage], StageKey: ph.Stage, Keys: ph.Keys, Token: newFormToken()}
	for i, k := range ph.Keys {
		s, _ := planStepByKey(k, ph.Stage)
		v.Tasks = append(v.Tasks, render.PlanTaskRow{Title: s.Title, Evidence: s.Evidence, Why: s.Why, Do: s.Do, Record: s.Record, First: i == 0})
		if k == "pricing" {
			v.PricingLink = true
		}
	}
	return v
}

func (h *PlanTasksHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.Role != domain.RoleOwner {
		http.Error(w, "Only the workspace owner can start tasks from a plan.", http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		ph, ok := planHandoffFromCookie(r)
		if !ok {
			h.render(w, r, http.StatusOK, render.PlanTasksView{Empty: true})
			return
		}
		h.render(w, r, http.StatusOK, planTasksView(ph))
	case http.MethodPost:
		h.confirm(w, r, acct)
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *PlanTasksHandler) confirm(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	// The form carries the plan, so a retry works after the cookie is gone.
	ph, ok := cleanPlanHandoff(planHandoff{Stage: r.PostFormValue("stage"), Idea: r.PostFormValue("idea"), Keys: r.PostForm["key"]})
	token := r.PostFormValue("token")
	if !ok || token == "" || len(token) > 64 {
		h.render(w, r, http.StatusBadRequest, render.PlanTasksView{Empty: true})
		return
	}
	if r.PostFormValue("confirm") != "yes" {
		v := planTasksView(ph)
		v.Token = token
		v.Error = "Tick the box to confirm. No tasks were created."
		h.render(w, r, http.StatusBadRequest, v)
		return
	}
	title := "Plan: " + ph.Idea
	if r := []rune(title); len(r) > 200 {
		title = string(r[:200])
	}
	tasks := make([]repository.PlanTask, 0, len(ph.Keys))
	for _, k := range ph.Keys {
		s, _ := planStepByKey(k, ph.Stage)
		tasks = append(tasks, repository.PlanTask{Title: s.Title, Notes: planTaskNotes(ph.Idea, s)})
	}
	_, _, err := repository.StartPlanTasks(r.Context(), h.Repos, acct.Workspace.ID, acct.User.ID, token, title, tasks)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "Only the workspace owner can start tasks from a plan.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Plan tasks:", err)
		v := planTasksView(ph)
		v.Token = token
		v.Error = "The tasks could not be created. Nothing was saved. Please try again."
		h.render(w, r, http.StatusInternalServerError, v)
	default:
		clearPlanHandoff(w, r)
		http.Redirect(w, r, "/tasks", http.StatusSeeOther)
	}
}
