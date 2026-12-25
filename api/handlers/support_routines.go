package handlers

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewSupportRoutinesHandler is AumKeeper staff's page for preparing a
// business's routines (#1683). Only ADMIN_EMAILS get in, and only for a
// business nobody has claimed yet or one whose owner's support access
// includes routines; everything else is 404. Staff enter the answers about
// the store and its times as estimates and prepare a set as drafts. The
// page has no way to turn a routine on, to change or remove one, or to
// confirm anything for the owner, and it saves nothing while the business
// has a routine that is on or paused. Each save is one transaction: the
// grant is read again, and the answers, their estimate mark and the record
// are kept together or not at all.
//
//	GET  /admin/prospects/{id}/routines   answers, times, sets, and what the owner still has to do
//	POST /admin/prospects/{id}/routines   do=store, do=times or do=prepare
func NewSupportRoutinesHandler(pool *pgxpool.Pool, isAdmin func(email string) bool, svc *services.RoutineService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		id, _ := strconv.Atoi(r.PathValue("id"))
		if !ok || isAdmin == nil || pool == nil || svc == nil || !isAdmin(acct.User.Email) || id <= 0 {
			http.NotFound(w, r)
			return
		}
		admin := acct.User.Email
		sup := services.SupportRoutines{Pool: pool, Routines: svc}
		path := "/admin/prospects/" + strconv.Itoa(id) + "/routines"
		if r.Method == http.MethodGet {
			page, err := sup.Page(r.Context(), id)
			if err != nil {
				supportRoutinesError(w, r, err)
				return
			}
			prospectPage(w, supportRoutinesTmpl, supportRoutinesView(page, path, r.URL.Query().Get("msg")))
			return
		}
		// Also accepts browsers that send only Origin (Safari before 16.4, #1357).
		if !httpsec.IsSameOrigin(r) {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		var err error
		msg := ""
		switch r.PostForm.Get("do") {
		case "store":
			err, msg = sup.SaveStore(r.Context(), admin, id, r.PostForm.Get("place"), r.PostForm.Get("night"), r.PostForm["has"]), "estimate-saved"
		case "times":
			err, msg = sup.SaveTimes(r.Context(), admin, id, r.PostForm.Get("shifts"), r.PostForm.Get("open"), r.PostForm.Get("close")), "estimate-saved"
		case "prepare":
			_, err = sup.Prepare(r.Context(), admin, id, r.PostForm.Get("package"))
			msg = "prepared"
		default:
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		if err != nil {
			supportRoutinesError(w, r, err)
			return
		}
		http.Redirect(w, r, path+"?msg="+msg, http.StatusSeeOther)
	})
}

func supportRoutinesError(w http.ResponseWriter, r *http.Request, err error) {
	switch problem := routineProblem(err); {
	case errors.Is(err, repository.ErrNotProspect):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrRoutinesStarted):
		http.Error(w, "This business has routines that are on or paused, so its owner and admins change them now. Nothing was saved.", http.StatusConflict)
	case problem != "":
		http.Error(w, problem, http.StatusBadRequest)
	default:
		log.Printf("support routines failed error_type=%T", err)
		http.Error(w, "Could not save", http.StatusServiceUnavailable)
	}
}

var supportRoutinesNotices = map[string]string{
	"estimate-saved": "Saved as an estimate. The owner is asked to check it and confirm it.",
	"prepared":       "Prepared as drafts. Nothing runs until the owner turns them on.",
}

func supportRoutinesView(p services.SupportRoutinesPage, path, msg string) map[string]any {
	setup := p.Setup
	var shifts []string
	for _, m := range setup.Settings.ShiftStarts {
		shifts = append(shifts, hhmm(m))
	}
	open, close := "", ""
	if k := setup.Settings.Kitchen; k != nil {
		open, close = hhmm(k.From), hhmm(k.To)
	}
	drafts := 0
	for _, x := range setup.Routines {
		if x.Status == domain.RoutineDraft {
			drafts++
		}
	}
	var missing []string
	for _, m := range setup.Missing {
		if !errors.Is(m, services.ErrEstimates) { // said in its own line below
			missing = append(missing, sentence(m.Error()))
		}
	}
	var packages []render.RoutinePackage
	for _, k := range routines.Packages {
		if _, list, err := routines.Load(k.Key); err == nil {
			packages = append(packages, render.RoutinePackage{Key: k.Key, Name: k.Name, About: k.About, Count: len(list)})
		}
	}
	estimated := ""
	if !setup.Estimated.IsZero() {
		estimated = setup.Estimated.UTC().Format("2006-01-02 15:04")
	}
	return map[string]any{
		"ID": p.Workspace.ID, "Name": p.Workspace.Name, "Path": path, "Msg": supportRoutinesNotices[msg],
		"Started": p.Started, "Unclaimed": p.Workspace.Unclaimed, "Drafts": drafts, "Estimated": estimated,
		"Missing": missing, "Alone": setup.Alone,
		"Places": placeChoices(setup.Site), "Nights": nightChoices(setup.Site), "Features": featureChoices(setup.Site),
		"Shifts": strings.Join(shifts, ", "), "Open": open, "Close": close, "Packages": packages,
	}
}

// placeChoices lists the places the library knows, a city or parish under
// its state, with the business's own marked.
func placeChoices(site routines.Site) []render.RoutineChoice {
	places, err := routines.Places()
	if err != nil {
		log.Println("❌ routine places:", err)
		return nil
	}
	at := ""
	if n := len(site.Jurisdictions); n > 0 {
		at = site.Jurisdictions[n-1]
	}
	var out []render.RoutineChoice
	for _, p := range places {
		name := p.Name
		for _, q := range places {
			if p.Within != "" && q.Key == p.Within {
				name = q.Name + ": " + p.Name
			}
		}
		out = append(out, render.RoutineChoice{Value: p.Key, Label: name, On: p.Key == at})
	}
	return out
}

func nightChoices(site routines.Site) []render.RoutineChoice {
	var out []render.RoutineChoice
	for _, n := range routines.Nights {
		out = append(out, render.RoutineChoice{Value: n.Key, Label: n.Name, On: site.Night() == n.Key})
	}
	return out
}

func featureChoices(site routines.Site) []render.RoutineChoice {
	var out []render.RoutineChoice
	for k, name := range routines.Features {
		out = append(out, render.RoutineChoice{Value: k, Label: name, On: slices.Contains(site.Has, k)})
	}
	slices.SortFunc(out, func(a, b render.RoutineChoice) int { return strings.Compare(a.Label, b.Label) })
	return out
}

// estimateLines words the answers AumKeeper staff entered, for the owner
// to read before confirming them. Every answer is listed, also an empty
// one, so that the owner confirms what is there and not what they assume.
func estimateLines(s services.Setup) []string {
	on := func(list []render.RoutineChoice) (labels []string) {
		for _, c := range list {
			if c.On {
				labels = append(labels, c.Label)
			}
		}
		return labels
	}
	or := func(labels []string, none string) string {
		if len(labels) == 0 {
			return none
		}
		return strings.Join(labels, ", ")
	}
	var shifts []string
	for _, m := range s.Settings.ShiftStarts {
		shifts = append(shifts, hhmm(m))
	}
	kitchen := "none"
	if k := s.Settings.Kitchen; k != nil && k.From == k.To {
		kitchen = "never closes"
	} else if k != nil {
		kitchen = "open " + hhmm(k.From) + " to " + hhmm(k.To)
	}
	return []string{
		"Shifts start at: " + or(shifts, "no times entered"),
		"Kitchen: " + kitchen,
		"At night: " + or(on(nightChoices(s.Site)), "not answered"),
		"Where the store is: " + or(on(placeChoices(s.Site)), "not on our list, so federal rules only"),
		"It has: " + or(on(featureChoices(s.Site)), "nothing ticked"),
	}
}

var supportRoutinesTmpl = mustProspectTemplate(`<p class="note"><a href="/admin/prospects/{{.ID}}/edit">Back</a></p>
<h1>Routines for {{.Name}}</h1>
{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
<p>Everything you save here is an estimate or a draft. Nothing runs until the owner has confirmed the answers and turned the routines on. You cannot turn a routine on, change or remove one, or confirm anything for the owner.</p>
{{if .Started}}<p role="status"><strong>This business has routines that are on or paused.</strong> Its owner and admins change them now, so nothing can be saved here.</p>
{{else}}<h2>Where things stand</h2>
<ul><li>{{.Drafts}} routines are waiting for the owner.</li>
{{if .Estimated}}<li>The owner has not confirmed the answers below (last entered {{.Estimated}} UTC).</li>{{end}}
{{range .Missing}}<li>Before anything can be turned on: {{.}}</li>{{end}}
{{range .Alone}}<li>Not safe for one person at night: {{.}}</li>{{end}}</ul>
<h2>The store</h2>
<form method="post" action="{{.Path}}"><input type="hidden" name="do" value="store">
<label>Where is it?<select name="place" style="font:inherit;min-height:44px"><option value="">Not on the list (federal rules only)</option>{{range .Places}}<option value="{{.Value}}"{{if .On}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<label>Who works at night?<select name="night" required style="font:inherit;min-height:44px"><option value="">Choose one</option>{{range .Nights}}<option value="{{.Value}}"{{if .On}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<p class="note">If you don't know, choose one person alone. It is the stricter plan: no work outside, in the kitchen or away from the counter at night, and a check-in every 2 hours.</p>
{{range .Features}}<label><input type="checkbox" name="has" value="{{.Value}}"{{if .On}} checked{{end}} style="width:auto;min-height:24px"> {{.Label}}</label>
{{end}}<button>Save the store as an estimate</button></form>
<h2>Times</h2>
<form method="post" action="{{.Path}}"><input type="hidden" name="do" value="times">
<label>When does each shift start?<input name="shifts" value="{{.Shifts}}" placeholder="06:00, 14:00, 22:00" maxlength="120" autocomplete="off"></label>
<label>Kitchen opens<input name="open" value="{{.Open}}" placeholder="10:00" maxlength="5" autocomplete="off"></label>
<label>Kitchen closes<input name="close" value="{{.Close}}" placeholder="22:00" maxlength="5" autocomplete="off"></label>
<p class="note">24-hour times, with commas between the shift starts. Leave both kitchen times empty if there is no kitchen. Only the owner can confirm that a cook stays until the kitchen is closed.</p>
<button>Save the times as an estimate</button></form>
<h2>Prepare a set</h2>
<p class="note">A set is fitted to the answers above, so save those first. A routine the business already has is not added twice.</p>
{{range .Packages}}<form method="post" action="{{$.Path}}"><input type="hidden" name="do" value="prepare"><input type="hidden" name="package" value="{{.Key}}">
<p><strong>{{.Name}}</strong><br><span class="note">{{.About}} {{.Count}} routines.</span></p><button>Prepare as drafts</button></form>
{{end}}{{end}}`)
