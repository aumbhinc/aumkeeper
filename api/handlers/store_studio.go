package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// Store Studio (#932, #934): the owner changes how their store looks in a
// draft, previews it, publishes exactly the draft they reviewed, and can
// restore any earlier published look. Owners and admins only. Every action
// works on the session's own workspace; nothing here takes a store, slug
// or workspace from the request.
//
//	GET  /online-store/design   the Studio page
//	POST /online-store/design   action=save|template|discard|publish|rollback

const storeStudioPath = "/online-store/design"

type storeStudioView struct {
	Account  render.AccountBar
	Store    repository.Storefront
	Draft    repository.StudioDraft
	Accents  []studioChoice
	Types    []studioChoice
	Sections []studioSection
	NavRows  []studioNavRow
	Versions []repository.StoreVersion
	Notice   string
	Error    string
	// Templates are the starting looks by kind of business (#1102).
	Templates []domain.StoreTemplate
	// HeroImage is whether the draft has its own hero picture (#925);
	// HeroTargets are the places the hero button can go.
	HeroImage   bool
	HeroTargets []studioChoice
	// Categories are the store's product categories, in the draft's order.
	Categories []studioCategory
	// Layouts and Featured are the layout choices (#1409).
	Layouts, Featured []studioChoice
}

type studioChoice struct {
	Value, Label string
	Selected     bool
}

// studioSection is one row of the section order form: Position is 0 when
// hidden, else 1-based.
type studioSection struct {
	Name, Label string
	Position    int
	Hideable    bool
	Positions   []int
}

var studioAccentLabels = map[string]string{
	"navy": "Navy (standard)", "pomegranate": "Pomegranate", "forest": "Forest",
	"plum": "Plum", "teal": "Teal", "charcoal": "Charcoal",
}

// studioTypeLabels name the approved type scales (#924). Stores always use
// the device's system font (docs/type-and-layout.md); a scale changes text
// size and headings only, never the font, and never loads one.
var studioTypeLabels = map[string]string{
	"standard": "Standard", "large": "Large (easier to read)", "compact": "Compact (smaller headings, more on screen)",
}

var studioLayoutLabels = map[string]string{
	"standard": "Standard", "kitchen": "Gas station and kitchen (food first)",
}

var studioSectionLabels = map[string]string{
	"hero": "Banner and headline", "pickup": "Pickup details", "categories": "Search and categories", "products": "Products",
}

var studioNotices = map[string]string{
	"saved":     "Draft saved. Customers still see your published design. Preview it, then publish when you're ready.",
	"template":  "Starting look added to your draft. Customers still see your published design. Preview it, then publish when you're ready.",
	"discarded": "Draft discarded. Your published design is unchanged.",
	"published": "Published. Customers see the new design now.",
	"restored":  "Restored. Customers see that earlier design now.",
}

var studioErrors = map[string]string{
	"invalid":  "Check the design: headlines are plain text up to 80 characters, the subline up to 200, a button needs both its text (up to 24 characters) and where it goes, menu labels up to 24, the search title up to 60, the search description up to 160, the about text up to 200, the featured category can't be hidden, and the product list must stay visible.",
	"conflict": "Someone changed the draft after you opened this page. Here is the latest draft; review it and try again.",
	"nodraft":  "There is no draft to publish. Make and save a change first.",
	"version":  "That design version was not found.",
}

// studioDB is the database the Studio needs: queries plus transactions
// for publish and restore.
type studioDB interface {
	repository.CommerceDB
	Begin(context.Context) (pgx.Tx, error)
}

// NewStoreStudioHandler serves the Store Studio page.
func NewStoreStudioHandler(db studioDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			studioPost(w, r, db, acct.User, ws)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		store, err := repository.OwnerStorefront(r.Context(), db, ws)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Redirect(w, r, "/online-store", http.StatusSeeOther)
			return
		}
		if err != nil {
			http.Error(w, "Store Studio is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		draft, err := repository.LoadStudioDraft(r.Context(), db, ws)
		if err != nil {
			http.Error(w, "Store Studio is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		versions, err := repository.StoreVersions(r.Context(), db, ws)
		if err != nil {
			http.Error(w, "Store Studio is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := storeStudioView{
			Account: accountBar(acct), Store: store, Draft: draft, Versions: versions,
			Templates: domain.StoreTemplates,
			Notice:    studioNotices[r.URL.Query().Get("done")], Error: studioErrors[r.URL.Query().Get("error")],
		}
		if err := studioHeroView(r, db, ws, &view); err != nil {
			http.Error(w, "Store Studio is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		theme := draft.Theme.Resolved()
		for _, a := range domain.StoreAccents {
			view.Accents = append(view.Accents, studioChoice{Value: a, Label: studioAccentLabels[a], Selected: a == theme.Accent})
		}
		for _, ty := range domain.StoreTypeScales {
			view.Types = append(view.Types, studioChoice{Value: ty, Label: studioTypeLabels[ty], Selected: ty == theme.Type})
		}
		for _, l := range domain.StoreLayouts {
			view.Layouts = append(view.Layouts, studioChoice{Value: l, Label: studioLayoutLabels[l], Selected: l == theme.Layout})
		}
		order := theme.Sections.List()
		positions := make([]int, len(domain.StoreSections))
		for i := range positions {
			positions[i] = i + 1
		}
		for _, s := range domain.StoreSections {
			pos := 0
			for i, v := range order {
				if v == s {
					pos = i + 1
				}
			}
			view.Sections = append(view.Sections, studioSection{Name: s, Label: studioSectionLabels[s], Position: pos, Hideable: s != "products", Positions: positions})
		}
		view.NavRows = studioNavRows(theme.Nav)
		if cats, err := repository.StoreCategories(r.Context(), db, ws); err == nil {
			view.Categories = studioCategoryRows(cats, theme.Categories)
			view.Featured = []studioChoice{{Label: "None", Selected: theme.Featured == ""}}
			for _, c := range cats {
				view.Featured = append(view.Featured, studioChoice{Value: c, Label: c, Selected: c == theme.Featured})
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := commercePages.ExecuteTemplate(w, "store_studio.html", view); err != nil {
			log.Printf("store studio render failed workspace=%d error_type=%T", ws, err)
		}
	})
}

func studioPost(w http.ResponseWriter, r *http.Request, db studioDB, user domain.User, ws int) {
	if !httpsec.IsSameOrigin(r) {
		http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	back := func(q string) { http.Redirect(w, r, storeStudioPath+"?"+q, http.StatusSeeOther) }
	number := func(k string) int {
		n, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get(k)))
		if err != nil || n < 0 {
			return -1
		}
		return n
	}
	ctx := r.Context()
	var err error
	done := ""
	switch r.PostForm.Get("action") {
	case "save":
		theme, ok := studioThemeFromForm(r.PostForm)
		if ok {
			var cats []string
			if cats, err = repository.StoreCategories(ctx, db, ws); err == nil {
				theme.Categories, ok = studioCategoriesFromForm(r.PostForm, cats)
				// Like the list above: only a category the store has.
				if !slices.Contains(cats, theme.Featured) {
					theme.Featured = ""
				}
			}
		}
		if err != nil {
			log.Printf("store studio categories failed workspace=%d error_type=%T", ws, err)
			http.Error(w, "Store Studio is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			back("error=invalid")
			return
		}
		_, err = repository.SaveStudioDraft(ctx, db, ws, user, theme, number("revision"))
		done = "saved"
	case "template":
		// The draft is read again here, so only saved text is kept; a page
		// opened before another change is refused by the revision check.
		var draft repository.StudioDraft
		if draft, err = repository.LoadStudioDraft(ctx, db, ws); err == nil {
			var theme domain.StoreTheme
			if theme, err = draft.Theme.ApplyTemplate(r.PostForm.Get("template")); err == nil {
				_, err = repository.SaveStudioDraft(ctx, db, ws, user, theme, number("revision"))
			}
		}
		done = "template"
	case "discard":
		err = repository.DiscardStudioDraft(ctx, db, ws)
		done = "discarded"
	case "publish":
		_, err = repository.PublishStudioDraft(ctx, db, ws, user, number("revision"))
		done = "published"
	case "rollback":
		_, err = repository.RollbackStorefront(ctx, db, ws, user, number("version"))
		done = "restored"
	default:
		http.Error(w, "Unknown action", http.StatusBadRequest)
		return
	}
	switch {
	case err == nil:
		back("done=" + done)
	case errors.Is(err, domain.ErrInvalidStoreTheme):
		back("error=invalid")
	case errors.Is(err, repository.ErrStudioDraftConflict):
		back("error=conflict")
	case errors.Is(err, repository.ErrNoStudioDraft):
		back("error=nodraft")
	case errors.Is(err, pgx.ErrNoRows) && done == "restored":
		back("error=version")
	case errors.Is(err, pgx.ErrNoRows):
		http.Redirect(w, r, "/online-store", http.StatusSeeOther)
	default:
		// Malformed numbers land here as invalid requests.
		if strings.HasPrefix(err.Error(), "invalid store") {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		log.Printf("store studio %s failed workspace=%d error_type=%T", done, ws, err)
		http.Error(w, "Store Studio is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
	}
}

// studioThemeFromForm reads the design form. Values outside the approved
// sets are left for domain validation to refuse.
func studioThemeFromForm(form map[string][]string) (domain.StoreTheme, bool) {
	get := func(k string) string {
		if v := form[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	t := domain.StoreTheme{
		Accent: get("accent"),
		Type:   get("type"),
		Hero: domain.StoreHero{
			Headline:     get("headline"),
			Subline:      get("subline"),
			HideBanner:   get("hide_banner") == "1",
			ButtonLabel:  get("button_label"),
			ButtonTarget: get("button_target"),
		},
		// Search text is one line: a textarea's line breaks become spaces.
		SEO: domain.StoreSEO{Title: oneLine(get("seo_title")), Description: oneLine(get("seo_description"))},
	}
	t.Promo = promoFromForm(get)
	t.Layout, t.About = get("layout"), oneLine(get("about"))
	t.OpenAllDay, t.Featured = get("open_all_day") == "1", get("featured")
	if t.Layout == domain.StoreLayouts[0] {
		t.Layout = "" // the default stays unset
	}
	if t.Accent == domain.StoreAccents[0] {
		t.Accent = "" // the default stays unset
	}
	if t.Type == domain.StoreTypeScales[0] {
		t.Type = ""
	}
	type placed struct {
		name     string
		pos, idx int
	}
	var shown []placed
	for i, s := range domain.StoreSections {
		v := get("section-" + s)
		if v == "" || v == "0" {
			continue
		}
		pos, err := strconv.Atoi(v)
		if err != nil || pos < 1 || pos > len(domain.StoreSections) {
			return domain.StoreTheme{}, false
		}
		shown = append(shown, placed{s, pos, i})
	}
	// The product list can never be hidden; an empty list would otherwise
	// fall back to the default order and quietly show it again.
	products := false
	for _, p := range shown {
		products = products || p.name == "products"
	}
	if !products {
		return domain.StoreTheme{}, false
	}
	sort.SliceStable(shown, func(a, b int) bool {
		if shown[a].pos != shown[b].pos {
			return shown[a].pos < shown[b].pos
		}
		return shown[a].idx < shown[b].idx
	})
	names := make([]string, len(shown))
	for i, p := range shown {
		names[i] = p.name
	}
	t.Sections = domain.SectionOrder(names...)
	if t.Sections == domain.SectionOrder(domain.DefaultStoreSections...) {
		t.Sections = "" // the default order stays unset
	}
	nav, ok := studioNavFromForm(get)
	if !ok {
		return domain.StoreTheme{}, false
	}
	t.Nav = nav
	return t, t.Validate() == nil
}

// oneLine collapses every run of whitespace, line breaks included, to one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
