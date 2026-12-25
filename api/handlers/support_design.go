package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// supportDesign lets AumKeeper staff prepare a store's website design as a
// Store Studio draft (#1403). The caller has already checked that admin is
// platform staff and that a POST is same-origin; the repository checks the
// owner's grant on every read and write. Nothing here can publish.
//
//	GET  /admin/prospects/{id}/design   the draft's text and colours
//	POST /admin/prospects/{id}/design   save the draft
func supportDesign(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, admin string, id int) {
	path := "/admin/prospects/" + strconv.Itoa(id) + "/design"
	if r.Method == http.MethodGet {
		d, err := repository.SupportStudioDraft(r.Context(), pool, id)
		if err != nil {
			supportDesignError(w, r, err)
			return
		}
		theme := d.Theme.Resolved()
		var accents, types []studioChoice
		for _, a := range domain.StoreAccents {
			accents = append(accents, studioChoice{Value: a, Label: studioAccentLabels[a], Selected: a == theme.Accent})
		}
		for _, t := range domain.StoreTypeScales {
			types = append(types, studioChoice{Value: t, Label: studioTypeLabels[t], Selected: t == theme.Type})
		}
		targets := []studioChoice{{Label: "No button", Selected: theme.Hero.ButtonTarget == ""}}
		for _, t := range domain.StoreHeroTargets {
			targets = append(targets, studioChoice{Value: t, Label: studioHeroTargetLabels[t], Selected: t == theme.Hero.ButtonTarget})
		}
		prospectPage(w, supportDesignTmpl, map[string]any{"ID": id, "Path": path, "D": d, "T": theme,
			"Accents": accents, "Types": types, "Targets": targets, "Saved": r.URL.Query().Get("msg") == "draft-saved"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	revision, err := strconv.Atoi(r.PostForm.Get("revision"))
	if err != nil || revision < 0 {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	get := func(k string) string { return strings.TrimSpace(r.PostForm.Get(k)) }
	err = repository.SaveSupportStudioDraft(r.Context(), pool, admin, id, repository.DesignCopy{
		Accent: get("accent"), Type: get("type"), Headline: get("headline"), Subline: get("subline"),
		ButtonLabel: get("button_label"), ButtonTarget: get("button_target"),
		SEOTitle: oneLine(get("seo_title")), SEODescription: oneLine(get("seo_description")),
	}, revision)
	if err != nil {
		supportDesignError(w, r, err)
		return
	}
	http.Redirect(w, r, path+"?msg=draft-saved", http.StatusSeeOther)
}

func supportDesignError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, repository.ErrNotProspect):
		http.NotFound(w, r)
	case errors.Is(err, pgx.ErrNoRows):
		http.Error(w, "This business has no online store yet. The owner sets it up first.", http.StatusConflict)
	case errors.Is(err, repository.ErrStudioDraftConflict):
		http.Error(w, "The draft changed after you opened this page, so nothing was saved. Go back, reload and try again.", http.StatusConflict)
	case errors.Is(err, domain.ErrInvalidStoreTheme):
		http.Error(w, studioErrors["invalid"], http.StatusBadRequest)
	default:
		log.Printf("support design failed error_type=%T", err)
		http.Error(w, "Could not save", http.StatusServiceUnavailable)
	}
}

var supportDesignTmpl = mustProspectTemplate(`<p class="note"><a href="/admin/prospects">Back</a></p>
<h1>Website design draft</h1>
{{if .Saved}}<p role="status">Draft saved. The live store has not changed.</p>{{end}}
<p>This saves a draft only. Customers see it after the owner reviews and publishes it in Store Studio.</p>
{{if .D.Changed}}<p class="note">A draft is waiting. Saving here changes that draft.</p>{{end}}
<form method="post" action="{{.Path}}"><input type="hidden" name="revision" value="{{.D.Revision}}">
<label>Headline<input name="headline" maxlength="80" value="{{.T.Hero.Headline}}"></label>
<label>Line under the headline<input name="subline" maxlength="200" value="{{.T.Hero.Subline}}"></label>
<label>Button text<input name="button_label" maxlength="24" value="{{.T.Hero.ButtonLabel}}"></label>
<label>Button goes to<select name="button_target" style="font:inherit;min-height:44px">{{range .Targets}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<label>Colour<select name="accent" style="font:inherit;min-height:44px">{{range .Accents}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<label>Text size<select name="type" style="font:inherit;min-height:44px">{{range .Types}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<label>Search title<input name="seo_title" maxlength="60" value="{{.T.SEO.Title}}"></label>
<label>Search description<input name="seo_description" maxlength="160" value="{{.T.SEO.Description}}"></label>
<button>Save draft</button></form>`)
