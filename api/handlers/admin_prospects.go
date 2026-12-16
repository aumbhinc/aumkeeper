package handlers

import (
	"bytes"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/prospectimport"
	"aumkeeper/internal/repository"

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
//	GET  /admin/prospects/{id}/preview        private, read-only storefront preview
func NewAdminProspectsHandler(pool *pgxpool.Pool, isAdmin func(email string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || isAdmin == nil || pool == nil || !isAdmin(acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		admin := acct.User.Email
		if r.Method == http.MethodPost && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		id, _ := strconv.Atoi(r.PathValue("id"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/prospects":
			rows, err := repository.ListProspects(r.Context(), pool)
			if err != nil {
				log.Println("❌ prospects list:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			prospectPage(w, prospectListTmpl, map[string]any{"Rows": rows, "Msg": r.URL.Query().Get("msg")})
		case r.Method == http.MethodPost && r.URL.Path == "/admin/prospects":
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			nid, err := repository.CreateProspect(r.Context(), pool, admin, repository.ProspectInput{
				Name: r.PostForm.Get("name"), Address: r.PostForm.Get("address"), Phone: r.PostForm.Get("phone"),
				TimeZone: r.PostForm.Get("timezone"), Category: r.PostForm.Get("category")})
			if err != nil {
				log.Println("❌ prospect create:", err)
				http.Error(w, "Could not create: name and address are required", http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, "/admin/prospects?msg=created-"+strconv.Itoa(nid), http.StatusSeeOther)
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
			prospectPage(w, prospectPreviewTmpl, p)
		default:
			http.NotFound(w, r)
		}
	})
}

func prospectPage(w http.ResponseWriter, t *template.Template, data any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	_, _ = w.Write(buf.Bytes())
}

const prospectStyle = `<style>body{font:16px/1.5 system-ui,sans-serif;max-width:44rem;margin:2rem auto;padding:0 1rem;color:#0b0c0e}a{color:#1e3a8a}label{display:block;margin-top:.75rem}input{font:inherit;min-height:44px;width:100%;box-sizing:border-box;padding:0 .5rem}button{font:inherit;font-weight:600;min-height:44px;padding:0 20px;border:0;border-radius:12px;background:#1e3a8a;color:#fff;margin-top:1rem}li{margin:.4rem 0}.note{color:#4b5563}@media(prefers-color-scheme:dark){body{background:#000;color:#f2f2f7}a{color:#9db4ff}.note{color:#a1a1aa}}</style></head><body>`

var prospectListTmpl = template.Must(template.New("l").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Unclaimed businesses</title>` + prospectStyle + `
<h1>Unclaimed businesses</h1><p class="note">Private. No owner account, no public store, no orders. <a href="/admin">Back to admin</a></p>
{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
<ul>{{range .Rows}}<li><strong>{{.Name}}</strong> · {{.Address}} · {{.Products}} items
<a href="/admin/prospects/{{.ID}}/preview">Open private preview</a>
<form method="post" action="/admin/prospects/{{.ID}}/import-delfina"><button>Import Delfina's Kitchen draft</button></form></li>{{else}}<li>None yet.</li>{{end}}</ul>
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
<p class="note">Prices below are historical references from the source, unconfirmed. No item is priced or published.</p>
<ul>{{range .Items}}<li><strong>{{.Name}}</strong> <span class="note">{{.Category}} ·
{{.PriceNote}}</span></li>{{else}}<li>No menu imported yet.</li>{{end}}</ul>
</body></html>`))
