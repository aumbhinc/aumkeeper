package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewSupportAccessHandler is the owner's page for scoped, revocable
// AumKeeper support access (#870):
//
//	GET  /support-access         status, grant form, what staff did
//	POST /support-access/grant   scopes + 7 or 30 days, confirm box
//	POST /support-access/revoke  ends access immediately
//
// Owners only; anyone else gets 404.
func NewSupportAccessHandler(pool *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || pool == nil || acct.Workspace == nil || acct.Role != domain.RoleOwner {
			http.NotFound(w, r)
			return
		}
		ws, now := acct.Workspace.ID, time.Now()
		if r.Method == http.MethodPost && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/support-access":
			d, err := repository.ActiveDelegation(r.Context(), pool, ws, now)
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			acts, _ := repository.DelegatedActions(r.Context(), pool, ws, 50)
			prospectPage(w, supportAccessTmpl, map[string]any{"D": d, "Acts": acts, "Msg": r.URL.Query().Get("msg"), "Name": acct.Workspace.Name})
		case r.Method == http.MethodPost && r.URL.Path == "/support-access/grant":
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			days, _ := strconv.Atoi(r.PostForm.Get("days"))
			if r.PostForm.Get("confirm") != "yes" {
				http.Error(w, "Tick the box to confirm", http.StatusBadRequest)
				return
			}
			err := repository.GrantDelegation(r.Context(), pool, acct.User.ID, acct.User.Email, ws, r.PostForm["scope"], days, now)
			supportDone(w, r, err, "granted")
		case r.Method == http.MethodPost && r.URL.Path == "/support-access/revoke":
			supportDone(w, r, repository.RevokeDelegation(r.Context(), pool, acct.User.ID, acct.User.Email, ws, now), "revoked")
		default:
			http.NotFound(w, r)
		}
	})
}

func supportDone(w http.ResponseWriter, r *http.Request, err error, msg string) {
	switch {
	case errors.Is(err, repository.ErrDelegationInvalid):
		http.Error(w, "Choose what to share and for how long (7 or 30 days)", http.StatusBadRequest)
	case errors.Is(err, repository.ErrNotProspect):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ support access:", err)
		http.Error(w, "Could not save", http.StatusServiceUnavailable)
	default:
		http.Redirect(w, r, "/support-access?msg="+msg, http.StatusSeeOther)
	}
}

var supportAccessTmpl = mustProspectTemplate(`<p class="note"><a href="/dashboard">Back to dashboard</a></p>
<h1>AumKeeper support access</h1>{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
<p>You can let AumKeeper staff help set up {{.Name}} for a limited time. They can never publish your store, change selling prices, turn on ordering or create orders. You can stop it at any time.</p>
{{if .D}}<p><strong>Access is on</strong> for {{range .D.Scopes}}{{.}} {{end}}until {{.D.ExpiresAt.Format "2006-01-02 15:04"}} UTC.</p>
<form method="post" action="/support-access/revoke"><button>Revoke access now</button></form>
{{else}}<p>Access is off.</p>{{end}}
<h2>Give access</h2><form method="post" action="/support-access/grant">
<label><input type="checkbox" name="scope" value="info" style="width:auto;min-height:24px"> Business info and opening hours</label>
<label><input type="checkbox" name="scope" value="catalog" style="width:auto;min-height:24px"> Menu items (names, descriptions, reference prices)</label>
<label>For how long<select name="days" style="font:inherit;min-height:44px"><option value="7">7 days</option><option value="30">30 days</option></select></label>
<label><input type="checkbox" name="confirm" value="yes" required style="width:auto;min-height:24px"> I understand AumKeeper staff can edit these parts of my business until access ends</label>
<button>Give access</button></form>
<h2>What staff did</h2><ul>{{range .Acts}}<li>{{.When.Format "2006-01-02 15:04"}} UTC · {{.Admin}} · {{.Action}} <span class="note">{{.Detail}}</span></li>{{else}}<li>Nothing yet.</li>{{end}}</ul>`)
