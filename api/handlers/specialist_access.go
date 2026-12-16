package handlers

import (
	"bytes"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewSpecialistAccessHandler is the owner's control over outside help
// (#870): who may run which Aum tools in their business, for how long, and
// a revoke button that stops the next request. It sits on the existing
// grants (#643); the executor checks the owner again in the database, so
// admins, members and AumKeeper staff cannot grant. Nobody gets access
// because they work at AumKeeper: staff need a grant like anyone else.
//
//	GET  /team/specialists              grants and the grant form (owner only)
//	POST /team/specialists              grant
//	POST /team/specialists/{id}/revoke  revoke at once
func NewSpecialistAccessHandler(exec *aum.Executor, pool *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		acct, ok := AccountFrom(r.Context())
		if !ok || acct.Workspace == nil || acct.IsStore() || acct.Role != domain.RoleOwner || exec == nil || pool == nil {
			http.Error(w, "Only the owner can manage outside help.", http.StatusForbidden)
			return
		}
		owner := aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role}
		view := map[string]any{"Msg": r.URL.Query().Get("msg")}
		if r.Method == http.MethodPost {
			if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
				http.Error(w, "Invalid request origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/team/specialists":
		case r.Method == http.MethodPost && r.URL.Path == "/team/specialists":
			msg, err := grantSpecialist(r, exec, pool, owner)
			if err != nil {
				log.Println("❌ specialist grant:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if msg != "" {
				view["Error"] = msg
				break
			}
			http.Redirect(w, r, "/team/specialists?msg=granted", http.StatusSeeOther)
			return
		case r.Method == http.MethodPost && r.PathValue("id") != "" && r.URL.Path == "/team/specialists/"+r.PathValue("id")+"/revoke":
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 {
				http.NotFound(w, r)
				return
			}
			_, err = exec.RevokeAccess(r.Context(), owner, id)
			switch {
			case errors.Is(err, aum.ErrNotFound):
				http.NotFound(w, r)
				return
			case errors.Is(err, aum.ErrDenied):
				http.Error(w, "Only the owner can manage outside help.", http.StatusForbidden)
				return
			case err != nil:
				log.Println("❌ specialist revoke:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			http.Redirect(w, r, "/team/specialists?msg=revoked", http.StatusSeeOther)
			return
		default:
			http.NotFound(w, r)
			return
		}
		grants, err := exec.Grants(r.Context(), owner)
		if errors.Is(err, aum.ErrDenied) {
			http.Error(w, "Only the owner can manage outside help.", http.StatusForbidden)
			return
		}
		if err != nil {
			log.Println("❌ specialist grants:", err)
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		rows := make([]specialistRow, 0, len(grants))
		for _, g := range grants {
			var email string
			_ = pool.QueryRow(r.Context(), `SELECT email FROM users WHERE id=$1`, g.SpecialistID).Scan(&email)
			rows = append(rows, specialistRow{Grant: g, Email: email, Live: g.Live(time.Now())})
		}
		view["Grants"] = rows
		view["Tools"] = grantableTools(exec)
		var buf bytes.Buffer
		if err := specialistTmpl.Execute(&buf, view); err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if view["Error"] != nil {
			w.WriteHeader(http.StatusBadRequest)
		}
		_, _ = w.Write(buf.Bytes())
	})
}

type specialistRow struct {
	aum.Grant
	Email string
	Live  bool
}

func grantableTools(exec *aum.Executor) []string {
	var out []string
	for _, n := range exec.Tools.Names() {
		if t, ok := exec.Tools.Lookup(n); ok && t.Specialists {
			out = append(out, n)
		}
	}
	return out
}

// grantSpecialist returns a message for the owner when the form is wrong,
// or an error when the grant could not be saved.
func grantSpecialist(r *http.Request, exec *aum.Executor, pool *pgxpool.Pool, owner aum.Actor) (string, error) {
	email, err := services.NormalizeEmail(r.PostForm.Get("email"))
	if err != nil {
		return "Enter the specialist's email.", nil
	}
	days, err := strconv.Atoi(r.PostForm.Get("days"))
	if err != nil || days < 1 || days > 30 {
		return "Choose 1 to 30 days.", nil
	}
	var (
		uid    int
		member bool
	)
	err = pool.QueryRow(r.Context(), `
		SELECT u.id, EXISTS (SELECT 1 FROM workspace_members m WHERE m.workspace_id=$2 AND m.user_id=u.id)
		FROM users u WHERE u.email=$1 AND u.email_verified_at IS NOT NULL`, email, owner.WorkspaceID).Scan(&uid, &member)
	if errors.Is(err, pgx.ErrNoRows) {
		return "That person needs an AumKeeper account with a confirmed email first.", nil
	}
	if err != nil {
		return "", err
	}
	if member {
		return "That person is already on your team. Change their role on the Team page instead.", nil
	}
	now := time.Now()
	_, err = exec.GrantAccess(r.Context(), owner, aum.Grant{
		SpecialistID: uid, Tools: r.PostForm["tool"], Consent: r.PostForm.Get("consent"),
		StartsAt: now, ExpiresAt: now.Add(time.Duration(days) * 24 * time.Hour),
	})
	switch {
	case errors.Is(err, aum.ErrBadGrant):
		return strings.TrimPrefix(err.Error(), aum.ErrBadGrant.Error()+": "), nil
	case errors.Is(err, aum.ErrDenied):
		return "Only the owner can manage outside help.", nil
	}
	return "", err
}

var specialistTmpl = template.Must(template.New("s").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Outside help</title>` + prospectStyle + `
<h1>Outside help</h1><p class="note">You decide who outside your team may work in your business, which tasks they may do and for how long. Revoking stops them at once. AumKeeper staff need your permission here too. <a href="/team">Team</a></p>
{{if .Msg}}<p role="status">{{if eq .Msg "granted"}}Access granted.{{else if eq .Msg "revoked"}}Access revoked.{{end}}</p>{{end}}
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
<h2>Who has access</h2><ul>{{range .Grants}}<li><strong>{{.Email}}</strong> · {{range $i, $t := .Tools}}{{if $i}}, {{end}}{{$t}}{{end}} ·
{{if .RevokedAt}}revoked {{.RevokedAt.Format "Jan 2 3:04 PM"}}{{else if .Live}}until {{.ExpiresAt.Format "Jan 2 3:04 PM"}}
<form method="post" action="/team/specialists/{{.ID}}/revoke"><button>Revoke</button></form>{{else}}ended{{end}}</li>{{else}}<li>Nobody outside your team.</li>{{end}}</ul>
<h2>Give access</h2><form method="post" action="/team/specialists">
<label>Their email<input name="email" type="email" required maxlength="254" autocomplete="off"></label>
<fieldset><legend>What they may do</legend>{{range .Tools}}<label><input type="checkbox" name="tool" value="{{.}}" style="width:auto;min-height:auto"> {{.}}</label>{{end}}</fieldset>
<label>For how many days (1 to 30)<input name="days" type="number" min="1" max="30" value="7" required></label>
<label>What you agree to<input name="consent" required minlength="10" maxlength="1000" placeholder="Set up my menu and opening hours"></label>
<button>Give access</button></form></body></html>`))
