package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5"
)

// The Store Studio hero picture (#925). It belongs to the draft: choosing or
// removing it never changes the live store until the draft is published.
// Owners and admins only, always for the session's own workspace.
//
//	GET  /online-store/design/hero-image   the draft picture (the owner's draft preview uses it)
//	POST /online-store/design/hero-image   action=upload (multipart "image") | remove
const studioHeroImagePath = storeStudioPath + "/hero-image"

// studioHeroMessages are shown on the Studio page for ?hero=<key>.
var studioHeroMessages = map[string]string{
	"saved":         "Hero picture added to your draft. Customers still see your published design.",
	"removed":       "Hero picture removed from your draft. Customers still see your published design.",
	"image-missing": "Choose a picture to upload.",
	"image-large":   "Choose a picture up to 5 MB.",
	"image-invalid": "Choose a readable JPEG, PNG, GIF or WebP picture up to 8000 × 8000 pixels.",
	"conflict":      "Someone changed the draft while you were uploading. Review it and try again.",
}

// NewStoreStudioHeroImageHandler serves and changes the draft hero picture.
func NewStoreStudioHeroImageHandler(db studioDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			data, contentType, err := repository.StudioHeroImage(r.Context(), db, ws)
			writeStorefrontBrand(w, r, data, contentType, err)
		case http.MethodPost:
			if !httpsec.IsSameOrigin(r) {
				http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
				return
			}
			studioHeroPost(w, r, db, acct, ws)
		default:
			w.Header().Set("Allow", "GET, HEAD, POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

func studioHeroPost(w http.ResponseWriter, r *http.Request, db studioDB, acct domain.Account, ws int) {
	back := func(key string) {
		http.Redirect(w, r, storeStudioPath+"?hero="+url.QueryEscape(key), http.StatusSeeOther)
	}
	ctx := r.Context()
	if r.URL.Query().Get("action") == "remove" {
		if err := repository.RemoveStudioHeroImage(ctx, db, ws); err != nil {
			log.Printf("store studio hero remove failed workspace=%d error_type=%T", ws, err)
			http.Error(w, "Store Studio is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
			return
		}
		back("removed")
		return
	}
	data, reason := readUploadedImage(w, r)
	if reason != "" {
		back(reason)
		return
	}
	// Same checks as every store picture: real type from the contents,
	// at most 5 MB and 8000 pixels a side.
	image, err := services.CheckProductImage(data)
	if err != nil {
		back("image-invalid")
		return
	}
	err = repository.SaveStudioHeroImage(ctx, db, ws, image)
	if err == nil {
		// A picture is a draft change: make sure a draft exists (and its
		// revision moves) so it can be reviewed and published.
		var d repository.StudioDraft
		if d, err = repository.LoadStudioDraft(ctx, db, ws); err == nil {
			_, err = repository.SaveStudioDraft(ctx, db, ws, acct.User, d.Theme, d.Revision)
		}
	}
	switch {
	case err == nil:
		back("saved")
	case errors.Is(err, repository.ErrStudioDraftConflict):
		back("conflict")
	case errors.Is(err, pgx.ErrNoRows):
		http.Redirect(w, r, "/online-store", http.StatusSeeOther)
	default:
		log.Printf("store studio hero save failed workspace=%d error_type=%T", ws, err)
		http.Error(w, "Store Studio is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
	}
}

var studioHeroTargetLabels = map[string]string{
	"products": "The product list", "search": "Search and categories",
}

// studioHeroView fills the hero parts of the Studio page: whether the draft
// has a picture, the button's possible targets, and the result of a picture
// upload or removal.
func studioHeroView(r *http.Request, db studioDB, ws int, v *storeStudioView) error {
	has, err := repository.HasStudioHeroImage(r.Context(), db, ws)
	if err != nil {
		return err
	}
	v.HeroImage = has
	for _, t := range domain.StoreHeroTargets {
		v.HeroTargets = append(v.HeroTargets, studioChoice{Value: t, Label: studioHeroTargetLabels[t], Selected: t == v.Draft.Theme.Hero.ButtonTarget})
	}
	if key := r.URL.Query().Get("hero"); studioHeroMessages[key] != "" {
		if key == "saved" || key == "removed" {
			v.Notice = studioHeroMessages[key]
		} else {
			v.Error = studioHeroMessages[key]
		}
	}
	return nil
}
