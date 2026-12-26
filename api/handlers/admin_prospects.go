package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/prospectimport"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewAdminProspectsHandler is AumKeeper staff's tool for private, unclaimed
// business workspaces (#868). Only ADMIN_EMAILS get in; everyone else,
// including owners of other businesses, gets 404. Nothing here sends email,
// invites anyone, publishes or takes orders.
//
//	GET  /admin/prospects                     list and create form
//	POST /admin/prospects                     create an unclaimed business
//	POST /admin/prospects/{id}/import-delfina load the Delfina's Kitchen draft
//	POST /admin/prospects/prepare             prepare a business from an uploaded reviewed draft
//	POST /admin/prospects/{id}/import-draft   load an uploaded draft of that same business
//	GET  /admin/prospects/{id}/preview        private, read-only storefront preview
//	GET  /admin/prospects/{id}/edit           edit business info, hours and menu items
//	POST /admin/prospects/{id}/info           save business info and hours
//	POST /admin/prospects/{id}/items/{item}/edit    save an item (reference price is unconfirmed)
//	POST /admin/prospects/{id}/items/{item}/remove  archive an item
//	GET  /admin/prospects/{id}/design         website design draft (support_design.go)
//	POST /admin/prospects/{id}/design         save the draft; only the owner publishes
//	GET  /admin/prospects/{id}/routines       routine setup as estimates and drafts (support_routines.go, its own handler)
//	POST /admin/prospects/{id}/routines       save an estimate or prepare a set; only the owner turns routines on
//	POST /admin/prospects/{id}/claim          email an owner claim link (sends email now)
//	POST /admin/prospects/{id}/claim/revoke   revoke the open owner claim
func NewAdminProspectsHandler(pool *pgxpool.Pool, isAdmin func(email string) bool) http.Handler {
	return NewAdminProspectsHandlerWithClaims(pool, isAdmin, nil, "")
}

// NewAdminProspectsHandlerWithClaims adds owner claim invitations (#869).
// Without a claim service the claim routes answer 404. baseURL is the app's
// public URL used to build the emailed claim link.
func NewAdminProspectsHandlerWithClaims(pool *pgxpool.Pool, isAdmin func(email string) bool, claims *services.OwnerClaimService, baseURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || isAdmin == nil || pool == nil || !isAdmin(acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		admin := acct.User.Email
		// Also accepts browsers that send only Origin (Safari before 16.4, #1357).
		if r.Method == http.MethodPost && !httpsec.IsSameOrigin(r) {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		id, _ := strconv.Atoi(r.PathValue("id"))
		item, _ := strconv.Atoi(r.PathValue("item"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/prospects":
			rows, err := repository.ListProspects(r.Context(), pool)
			if err != nil {
				log.Println("❌ prospects list:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			deleg, _ := repository.AdminDelegations(r.Context(), pool)
			prospectPage(w, prospectListTmpl, map[string]any{"Delegations": deleg, "Rows": rows, "Msg": r.URL.Query().Get("msg")})
		case r.Method == http.MethodPost && r.URL.Path == "/admin/prospects":
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			nid, reused, err := repository.CreateOrFindProspect(r.Context(), pool, admin, repository.ProspectInput{
				Name: r.PostForm.Get("name"), Address: r.PostForm.Get("address"), Phone: r.PostForm.Get("phone"),
				TimeZone: r.PostForm.Get("timezone"), Category: r.PostForm.Get("category")})
			switch {
			case errors.Is(err, repository.ErrProspectClaimed):
				http.Error(w, "This business has been claimed by its owner, so no private copy is made", http.StatusConflict)
			case errors.Is(err, repository.ErrAmbiguousProspect):
				http.Error(w, "More than one business already has this name and address. Nothing was created.", http.StatusConflict)
			case err != nil:
				log.Println("❌ prospect create:", err)
				http.Error(w, "Could not create: name and address are required", http.StatusBadRequest)
			case reused:
				// Nothing new: the business and location already has its
				// private workspace.
				http.Redirect(w, r, "/admin/prospects?msg=already-exists-"+strconv.Itoa(nid)+"-nothing-created", http.StatusSeeOther)
			default:
				http.Redirect(w, r, "/admin/prospects?msg=created-"+strconv.Itoa(nid), http.StatusSeeOther)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/admin/prospects/prepare":
			// Real businesses' drafts come from a private source, never from
			// this public repository (#1255).
			d, ok := readDraftUpload(w, r)
			if !ok {
				return
			}
			p, err := repository.PrepareProspect(r.Context(), pool, admin, d)
			switch {
			case errors.Is(err, repository.ErrProspectClaimed):
				http.Error(w, "This business has been claimed by its owner, so it is not prepared again", http.StatusConflict)
			case errors.Is(err, repository.ErrAmbiguousProspect):
				http.Error(w, "More than one business already has this name and address. Nothing was saved. Load the draft into the right one with its own Load button.", http.StatusConflict)
			case err != nil:
				log.Println("❌ prospect prepare:", err)
				http.Error(w, "Could not prepare the business. Nothing was saved; try again.", http.StatusServiceUnavailable)
			case p.Resumed:
				http.Redirect(w, r, "/admin/prospects?msg=already-prepared-"+strconv.Itoa(p.ID)+"-nothing-created-added-"+strconv.Itoa(p.Created)+"-missing-items", http.StatusSeeOther)
			default:
				http.Redirect(w, r, "/admin/prospects?msg=prepared-"+strconv.Itoa(p.ID)+"-with-"+strconv.Itoa(p.Created)+"-items", http.StatusSeeOther)
			}
		case r.Method == http.MethodPost && id > 0 && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/import-draft":
			d, ok := readDraftUpload(w, r)
			if !ok {
				return
			}
			c, e, err := repository.ImportMatchingDraft(r.Context(), pool, admin, id, d)
			switch {
			case errors.Is(err, repository.ErrNotProspect):
				http.NotFound(w, r)
			case errors.Is(err, repository.ErrDraftMismatch):
				http.Error(w, "This draft describes another business or location, so nothing was loaded", http.StatusConflict)
			case err != nil:
				log.Println("❌ prospect import:", err)
				http.Error(w, "Import failed. Nothing was saved; try again.", http.StatusServiceUnavailable)
			default:
				http.Redirect(w, r, "/admin/prospects?msg=imported-"+strconv.Itoa(c)+"-new-"+strconv.Itoa(e)+"-existing", http.StatusSeeOther)
			}
		case r.Method == http.MethodPost && r.PathValue("id") != "" && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/import-delfina":
			d, err := prospectimport.DelfinaDraft()
			if err != nil {
				http.Error(w, "Draft invalid", http.StatusInternalServerError)
				return
			}
			c, e, err := repository.ImportProspectDraft(r.Context(), pool, admin, id, d)
			if errors.Is(err, repository.ErrNotProspect) || id <= 0 {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				log.Println("❌ prospect import:", err)
				http.Error(w, "Import failed", http.StatusServiceUnavailable)
				return
			}
			http.Redirect(w, r, "/admin/prospects?msg=imported-"+strconv.Itoa(c)+"-new-"+strconv.Itoa(e)+"-existing", http.StatusSeeOther)
		case r.Method == http.MethodGet && r.PathValue("id") != "" && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/preview":
			p, err := repository.PreviewProspect(r.Context(), pool, admin, id)
			if errors.Is(err, repository.ErrNotProspect) || id <= 0 {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if hours, err := repository.ProspectHours(r.Context(), pool, id); err == nil {
				p.HoursLines = pickupHoursLines(hours)
			}
			prospectPage(w, prospectPreviewTmpl, p)
		case r.Method == http.MethodGet && id > 0 && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/edit":
			unclaimed, scopes, err := repository.ProspectAccess(r.Context(), pool, id)
			if errors.Is(err, repository.ErrNotProspect) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			p, hours, items, err := repository.ProspectForEdit(r.Context(), pool, id)
			if errors.Is(err, repository.ErrNotProspect) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			days := make([]pickupDayRow, 7)
			for d := range days {
				days[d] = pickupDayRow{Weekday: d, Name: time.Weekday(d).String()}
			}
			for _, h := range hours {
				if days[h.Weekday].Opens == "" { // one interval per day on this form
					days[h.Weekday].Opens, days[h.Weekday].Closes = clockInput(h.Opens), clockInput(h.Closes)
				}
			}
			rows := make([]prospectItemRow, len(items))
			for i, it := range items {
				rows[i] = prospectItemRow{ProductID: it.ProductID, Name: it.Name, Category: it.Category, Description: it.Description}
				if it.HistoricalPriceCents != nil {
					c := *it.HistoricalPriceCents
					rows[i].Price = fmt.Sprintf("%d.%02d", c/100, c%100)
				}
			}
			cl, _ := repository.OwnerClaimStatuses(r.Context(), pool, id, time.Now())
			canInfo, canCatalog := unclaimed || slices.Contains(scopes, "info"), unclaimed || slices.Contains(scopes, "catalog")
			prospectPage(w, prospectEditTmpl, map[string]any{"Claims": cl, "CanClaim": claims != nil && unclaimed, "Delegated": !unclaimed,
				"CanDesign": unclaimed || slices.Contains(scopes, "design"), "CanRoutines": unclaimed || slices.Contains(scopes, "routines"), "CanInfo": canInfo, "CanCatalog": canCatalog, "P": p, "Days": days, "Items": rows, "Msg": r.URL.Query().Get("msg")})
		case (r.Method == http.MethodGet || r.Method == http.MethodPost) && id > 0 && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/design":
			supportDesign(w, r, pool, admin, id)
		case r.Method == http.MethodPost && id > 0 && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/info":
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			hours, _, _, ok := parsePickupHours(r.PostForm)
			if !ok {
				http.Error(w, "Check the opening hours: enter both times for each open day", http.StatusBadRequest)
				return
			}
			err := repository.EditProspectInfo(r.Context(), pool, admin, id, repository.ProspectInput{
				Name: r.PostForm.Get("name"), Address: r.PostForm.Get("address"), Phone: r.PostForm.Get("phone"),
				TimeZone: r.PostForm.Get("timezone"), Category: r.PostForm.Get("category")}, hours)
			prospectEditDone(w, r, id, err, "info-saved")
		case r.Method == http.MethodPost && id > 0 && item > 0 && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/items/"+r.PathValue("item")+"/edit":
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			cents, ok := parseReferencePrice(r.PostForm.Get("price"))
			if !ok {
				http.Error(w, "Reference price must be a number such as 12.50", http.StatusBadRequest)
				return
			}
			err := repository.EditProspectItem(r.Context(), pool, admin, id, item, r.PostForm.Get("name"), r.PostForm.Get("category"), r.PostForm.Get("description"), cents)
			prospectEditDone(w, r, id, err, "item-saved")
		case r.Method == http.MethodPost && id > 0 && item > 0 && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/items/"+r.PathValue("item")+"/remove":
			prospectEditDone(w, r, id, repository.RemoveProspectItem(r.Context(), pool, admin, id, item), "item-removed")
		case r.Method == http.MethodPost && id > 0 && claims != nil && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/claim":
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			if r.PostForm.Get("confirm") != "yes" {
				http.Error(w, "Tick the box to confirm that an email is sent to this address now", http.StatusBadRequest)
				return
			}
			err := claims.Invite(r.Context(), admin, id, r.PostForm.Get("email"), strings.TrimRight(baseURL, "/")+"/claim")
			switch {
			case errors.Is(err, services.ErrClaimNotProspect):
				http.NotFound(w, r)
			case errors.Is(err, services.ErrInvalidEmail):
				http.Error(w, "Enter a valid email address", http.StatusBadRequest)
			case errors.Is(err, services.ErrAlreadyMember):
				http.Error(w, "That email already belongs to a business, so it cannot own another one", http.StatusConflict)
			case errors.Is(err, services.ErrMailUnavailable):
				http.Error(w, "The email could not be sent, so no claim was created. Try again.", http.StatusServiceUnavailable)
			case err != nil:
				log.Println("❌ owner claim invite:", err)
				http.Error(w, "Could not create the claim", http.StatusServiceUnavailable)
			default:
				http.Redirect(w, r, "/admin/prospects/"+strconv.Itoa(id)+"/edit?msg=claim-email-sent", http.StatusSeeOther)
			}
		case r.Method == http.MethodPost && id > 0 && claims != nil && r.URL.Path == "/admin/prospects/"+r.PathValue("id")+"/claim/revoke":
			prospectEditDone(w, r, id, repository.RevokeOwnerClaim(r.Context(), pool, admin, id, 0, time.Now()), "claim-revoked")
		default:
			http.NotFound(w, r)
		}
	})
}

// readDraftUpload reads one reviewed draft, as an uploaded file (draft_file)
// or pasted JSON (draft_json). On failure it has already answered.
func readDraftUpload(w http.ResponseWriter, r *http.Request) (prospectimport.Draft, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, prospectimport.MaxDraftBytes+64<<10)
	err := r.ParseMultipartForm(prospectimport.MaxDraftBytes + 64<<10)
	if errors.Is(err, http.ErrNotMultipart) {
		err = r.ParseForm()
	}
	if err != nil {
		http.Error(w, "Invalid form or the draft is too large", http.StatusBadRequest)
		return prospectimport.Draft{}, false
	}
	raw := []byte(r.PostFormValue("draft_json"))
	if f, _, err := r.FormFile("draft_file"); err == nil {
		defer f.Close()
		if raw, err = io.ReadAll(io.LimitReader(f, prospectimport.MaxDraftBytes+1)); err != nil {
			http.Error(w, "Could not read the draft file", http.StatusBadRequest)
			return prospectimport.Draft{}, false
		}
	}
	d, err := prospectimport.Parse(raw)
	if err != nil {
		http.Error(w, "Draft not accepted: "+err.Error(), http.StatusBadRequest)
		return prospectimport.Draft{}, false
	}
	return d, true
}

func prospectEditDone(w http.ResponseWriter, r *http.Request, id int, err error, msg string) {
	switch {
	case errors.Is(err, repository.ErrNotProspect):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrProspectInvalid):
		http.Error(w, "Could not save: check the values (time zone must be a valid name such as America/Denver; name and address are required)", http.StatusBadRequest)
	case err != nil:
		log.Println("❌ prospect edit:", err)
		http.Error(w, "Could not save", http.StatusServiceUnavailable)
	default:
		http.Redirect(w, r, "/admin/prospects/"+strconv.Itoa(id)+"/edit?msg="+msg, http.StatusSeeOther)
	}
}

type prospectItemRow struct {
	ProductID                          int
	Name, Category, Description, Price string
}

// parseReferencePrice reads "12.50" into cents; blank means no reference.
func parseReferencePrice(v string) (*int64, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, true
	}
	whole, frac, _ := strings.Cut(v, ".")
	if whole == "" || len(whole) > 7 || len(frac) > 2 {
		return nil, false
	}
	var c int64
	for _, ch := range whole + frac + strings.Repeat("0", 2-len(frac)) {
		if ch < '0' || ch > '9' {
			return nil, false
		}
		c = c*10 + int64(ch-'0')
	}
	return &c, true
}

func prospectPage(w http.ResponseWriter, t *template.Template, data any) {
	prospectPageStatus(w, http.StatusOK, t, data)
}

func prospectPageStatus(w http.ResponseWriter, status int, t *template.Template, data any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

const prospectStyle = `<style>body{font:16px/1.5 system-ui,sans-serif;max-width:44rem;margin:2rem auto;padding:0 1rem;color:#0b0c0e}a{color:#1e3a8a}label{display:block;margin-top:.75rem}input{font:inherit;min-height:44px;width:100%;box-sizing:border-box;padding:0 .5rem}button{font:inherit;font-weight:600;min-height:44px;padding:0 20px;border:0;border-radius:12px;background:#1e3a8a;color:#fff;margin-top:1rem}li{margin:.4rem 0}.note{color:#4b5563}@media(prefers-color-scheme:dark){body{background:#000;color:#f2f2f7}a{color:#9db4ff}.note{color:#a1a1aa}}</style></head><body>`

var prospectListTmpl = template.Must(template.New("l").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Unclaimed businesses</title>` + prospectStyle + `
<h1>Unclaimed businesses</h1><p class="note">Private. No owner account, no public store, no orders. <a href="/admin">Back to admin</a></p>
{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
<ul>{{range .Rows}}<li><strong>{{.Name}}</strong> · {{.Address}} · {{.Products}} items
<a href="/admin/prospects/{{.ID}}/preview">Open private preview</a> ·
<a href="/admin/prospects/{{.ID}}/edit">Edit</a> ·
<a href="/admin/prospects/{{.ID}}/package">Onboarding package</a>
<form method="post" action="/admin/prospects/{{.ID}}/import-delfina"><button>Import Delfina's Kitchen draft</button></form>
<form method="post" action="/admin/prospects/{{.ID}}/import-draft" enctype="multipart/form-data"><label>Load this business's draft file<input type="file" name="draft_file" accept="application/json,.json" required></label><button>Load missing items</button></form></li>{{else}}<li>None yet.</li>{{end}}</ul>
<h2>Prepare from a reviewed draft</h2>
<p class="note">Upload one business's reviewed draft file from your private records. It creates one private, unclaimed workspace for that business and location, or adds any missing items to the one already prepared. Items keep their sourced price as an unconfirmed reference only; nothing is priced, published or sent.</p>
<form method="post" action="/admin/prospects/prepare" enctype="multipart/form-data">
<label>Draft file<input type="file" name="draft_file" accept="application/json,.json" required></label>
<button>Prepare privately</button></form>
{{if .Delegations}}<h2>Owner-granted support access</h2><ul>{{range .Delegations}}<li>{{.Name}} · {{range .Scopes}}{{.}} {{end}}· until {{.ExpiresAt.Format "2006-01-02 15:04"}} UTC
<a href="/admin/prospects/{{.WorkspaceID}}/edit">Open</a></li>{{end}}</ul>{{end}}
<h2>Create</h2><form method="post" action="/admin/prospects">
<label>Name<input name="name" required maxlength="120"></label>
<label>Address<input name="address" required maxlength="320"></label>
<label>Phone<input name="phone" maxlength="40"></label>
<label>Time zone<input name="timezone" placeholder="America/Denver" maxlength="64"></label>
<label>Category<input name="category" placeholder="Restaurant" maxlength="64"></label>
<button>Create unclaimed business</button></form></body></html>`))

var prospectPreviewTmpl = template.Must(template.New("p").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Private preview</title>` + prospectStyle + `
<p class="note">Private preview for AumKeeper staff only. Not public. Ordering is off. <a href="/admin/prospects">Back</a></p>
<h1>{{.Name}}</h1><p>{{.Address}}{{if .Phone}} · {{.Phone}}{{end}}</p>
<p><a href="/admin/prospects/{{.ID}}/edit">Edit business, hours and menu</a></p>
{{if .HoursLines}}<ul>{{range .HoursLines}}<li>{{.}}</li>{{end}}</ul>{{end}}
<p class="note">Prices below are historical references from the source, unconfirmed. No item is priced or published.</p>
<ul>{{range .Items}}<li><strong>{{.Name}}</strong> <span class="note">{{.Category}} ·
{{.PriceNote}}</span>{{if .Description}}<br>{{.Description}}{{end}}</li>{{else}}<li>No menu imported yet.</li>{{end}}</ul>
</body></html>`))

var prospectEditTmpl = template.Must(template.New("e").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Edit unclaimed business</title>` + prospectStyle + `
<p class="note">Private. Nothing here publishes the business or takes orders. <a href="/admin/prospects">Back</a> · <a href="/admin/prospects/{{.P.ID}}/preview">Private preview</a></p>
<h1>Edit {{.P.Name}}</h1>{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
{{if .Delegated}}<p class="note">Owner-granted support access. Publishing, selling prices, the store switch and orders are not available here.</p>{{end}}
{{if .CanDesign}}<p><a href="/admin/prospects/{{.P.ID}}/design">Prepare the website design (draft)</a></p>{{end}}
{{if .CanRoutines}}<p><a href="/admin/prospects/{{.P.ID}}/routines">Prepare the routines (estimates and drafts)</a></p>{{end}}
{{if .CanInfo}}<form method="post" action="/admin/prospects/{{.P.ID}}/info">
<label>Name<input name="name" required maxlength="120" value="{{.P.Name}}"></label>
<label>Address<input name="address" required maxlength="320" value="{{.P.Address}}"></label>
<label>Phone<input name="phone" maxlength="40" value="{{.P.Phone}}"></label>
<label>Time zone<input name="timezone" placeholder="America/Denver" maxlength="64" value="{{.P.TimeZone}}"></label>
<label>Category<input name="category" maxlength="64" value="{{.P.Category}}"></label>
<h2>Opening hours</h2><p class="note">Leave both times blank for a closed day.</p>
{{range .Days}}<label>{{.Name}} opens<input type="time" name="opens-{{.Weekday}}" value="{{.Opens}}"></label>
<label>{{.Name}} closes<input type="time" name="closes-{{.Weekday}}" value="{{.Closes}}"></label>
{{end}}<button>Save business and hours</button></form>{{end}}
{{if .CanClaim}}<h2>Hand over to the owner</h2>
<p class="note">The owner gets a one-time link by email. You never see the link. Status only below.</p>
{{range .Claims}}<p>{{.Email}} · sent {{.CreatedAt.Format "2006-01-02 15:04"}} UTC · expires {{.ExpiresAt.Format "2006-01-02 15:04"}} UTC ·
{{if .Accepted}}accepted{{else if .Revoked}}revoked{{else if .Expired}}expired{{else}}open{{end}}</p>{{end}}
<form method="post" action="/admin/prospects/{{.P.ID}}/claim">
<label>Owner email<input type="email" name="email" required maxlength="254" autocomplete="off"></label>
<p><strong>This sends an email to this address now.</strong> A new claim cancels the previous open one.</p>
<label><input type="checkbox" name="confirm" value="yes" required style="width:auto;min-height:24px"> I confirm: send the email to this address now</label>
<button>Send owner claim email</button></form>
<form method="post" action="/admin/prospects/{{.P.ID}}/claim/revoke"><button>Revoke open claim</button></form>{{end}}
{{if .CanCatalog}}<h2>Menu items</h2><p class="note">Reference prices are unconfirmed history, never a selling price. Items stay unpublished.</p>
{{range .Items}}<form method="post" action="/admin/prospects/{{$.P.ID}}/items/{{.ProductID}}/edit">
<label>Name<input name="name" required maxlength="120" value="{{.Name}}"></label>
<label>Category<input name="category" maxlength="64" value="{{.Category}}"></label>
<label>Description<input name="description" maxlength="1000" value="{{.Description}}"></label>
<label>Unconfirmed reference price (dollars)<input name="price" inputmode="decimal" maxlength="10" value="{{.Price}}"></label>
<button>Save item</button></form>
<form method="post" action="/admin/prospects/{{$.P.ID}}/items/{{.ProductID}}/remove"><button>Remove item</button></form><hr>
{{else}}<p>No menu items.</p>{{end}}{{end}}</body></html>`))

// mustProspectTemplate wraps body in the shared private-page shell.
func mustProspectTemplate(body string) *template.Template {
	return template.Must(template.New("p").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Support access</title>` + prospectStyle + body + `</body></html>`))
}
