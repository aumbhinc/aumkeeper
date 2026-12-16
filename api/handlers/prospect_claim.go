package handlers

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewProspectOwnerInviteHandler lets AumKeeper staff make, see and cancel
// the owner invitation of an unclaimed business (#869). Only ADMIN_EMAILS
// get in; everyone else gets 404. It sends no email: the link is shown
// once, for the founder to send to the owner themselves.
//
//	GET  /admin/prospects/{id}/owner                 invitation status and form
//	POST /admin/prospects/{id}/owner-invite          make (or replace) the invitation
//	POST /admin/prospects/{id}/owner-invite/revoke   cancel the open invitation
func NewProspectOwnerInviteHandler(pool *pgxpool.Pool, isAdmin func(email string) bool, baseURL string, dev bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || isAdmin == nil || pool == nil || !isAdmin(acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		base := "/admin/prospects/" + r.PathValue("id")
		view := map[string]any{"ID": id, "Msg": r.URL.Query().Get("msg")}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base+"/owner":
		case r.Method == http.MethodPost && r.URL.Path == base+"/owner-invite":
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			link, ok := publicURL(baseURL, dev, r, "/claim")
			if !ok {
				http.Error(w, "BASE_URL is not set, so no link can be made", http.StatusServiceUnavailable)
				return
			}
			token, inv, err := repository.CreateOwnerInvite(r.Context(), pool, acct.User.Email, id, r.PostForm.Get("email"), now())
			switch {
			case errors.Is(err, repository.ErrNotProspect):
				http.NotFound(w, r)
				return
			case errors.Is(err, repository.ErrInviteEmail), errors.Is(err, repository.ErrClaimHasWorkspace):
				view["Error"] = err.Error()
			case err != nil:
				log.Println("❌ owner invite:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			default:
				// Shown once. Only its hash is stored, so it cannot be
				// shown again; making a new one cancels this one.
				view["Link"] = link + "?token=" + token
				view["Created"] = inv
			}
		case r.Method == http.MethodPost && r.URL.Path == base+"/owner-invite/revoke":
			err := repository.RevokeOwnerInvite(r.Context(), pool, acct.User.Email, id, now())
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				log.Println("❌ owner invite revoke:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			msg := "cancelled"
			if err != nil {
				msg = "nothing-to-cancel"
			}
			http.Redirect(w, r, base+"/owner?msg="+msg, http.StatusSeeOther)
			return
		default:
			http.NotFound(w, r)
			return
		}
		invites, err := repository.OwnerInvites(r.Context(), pool, id)
		if err != nil {
			log.Println("❌ owner invites:", err)
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		view["Invites"] = invites
		view["Now"] = now()
		prospectPage(w, ownerInviteTmpl, view)
	})
}

// AccountLookup returns the account for a session cookie value, or an
// error if it is not a signed-in session.
type AccountLookup func(ctx context.Context, session string) (domain.Account, error)

// NewProspectClaimHandler is the owner's side of #869. Mount it without
// RequireWorkspace: the owner is signed in but has no business yet.
//
//	GET  /claim?token=…   says what claiming does, and whether they can
//	POST /claim           token → claim the business as its only owner
func NewProspectClaimHandler(pool *pgxpool.Pool, account AccountLookup) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if pool == nil || account == nil {
			http.NotFound(w, r)
			return
		}
		var token string
		switch r.Method {
		case http.MethodGet:
			token = r.URL.Query().Get("token")
		case http.MethodPost:
			if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
				http.Error(w, "Invalid request origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1024)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			token = r.PostForm.Get("token")
		default:
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		hash, ok := repository.HashClaimToken(token)
		if !ok {
			claimPage(w, http.StatusBadRequest, map[string]any{"Error": claimMessage(repository.ErrClaimInvalid, "")})
			return
		}
		inv, err := repository.OwnerInviteByToken(r.Context(), pool, hash, now())
		if err != nil && !errors.Is(err, repository.ErrClaimInvalid) {
			log.Println("❌ claim lookup:", err)
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		var acct domain.Account
		signedIn := false
		if c, cerr := r.Cookie(SessionCookie); cerr == nil {
			if a, aerr := account(r.Context(), c.Value); aerr == nil && a.User.ID > 0 && a.StoreStaffID == 0 {
				acct, signedIn = a, true
			}
		}
		if r.Method == http.MethodGet {
			view := map[string]any{"Token": token, "Business": inv.Workspace, "For": maskEmail(inv.Email), "SignedIn": signedIn}
			switch {
			case err != nil:
				claimPage(w, http.StatusBadRequest, map[string]any{"Error": claimMessage(err, "")})
				return
			case !signedIn:
				view["NeedSignIn"] = true
			case acct.User.Email != inv.Email:
				view["Error"] = claimMessage(repository.ErrClaimWrongEmail, inv.Email)
			case acct.Workspace != nil:
				view["Error"] = claimMessage(repository.ErrClaimHasWorkspace, "")
			case acct.User.EmailVerifiedAt == nil:
				view["Error"] = claimMessage(repository.ErrClaimUnverified, "")
			default:
				view["CanClaim"] = true
			}
			claimPage(w, http.StatusOK, view)
			return
		}
		if !signedIn {
			claimPage(w, http.StatusUnauthorized, map[string]any{"Business": inv.Workspace, "For": maskEmail(inv.Email), "NeedSignIn": err == nil, "Token": token})
			return
		}
		ws, cerr := repository.ClaimProspect(r.Context(), pool, hash, acct.User.ID, now())
		if cerr != nil {
			switch {
			case errors.Is(cerr, repository.ErrClaimInvalid), errors.Is(cerr, repository.ErrClaimWrongEmail),
				errors.Is(cerr, repository.ErrClaimUnverified), errors.Is(cerr, repository.ErrClaimHasWorkspace),
				errors.Is(cerr, repository.ErrClaimAlreadyClaimed):
				claimPage(w, http.StatusConflict, map[string]any{"Error": claimMessage(cerr, inv.Email)})
			default:
				log.Println("❌ claim:", cerr)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		log.Printf("🔑 user id=%d claimed workspace id=%d", acct.User.ID, ws)
		http.Redirect(w, r, "/dashboard?claimed=1", http.StatusSeeOther)
	})
}

func claimMessage(err error, inviteEmail string) string {
	switch {
	case errors.Is(err, repository.ErrClaimWrongEmail):
		return "This invitation is for " + maskEmail(inviteEmail) + ". Sign out, then sign in with that email and open the link again."
	case errors.Is(err, repository.ErrClaimUnverified):
		return "Your email is not confirmed yet. Sign in with the link we email you, then open this invitation again."
	case errors.Is(err, repository.ErrClaimHasWorkspace):
		return "This email already belongs to a business on AumKeeper, so it cannot claim another one yet. Ask AumKeeper for a new invitation to a different email."
	case errors.Is(err, repository.ErrClaimAlreadyClaimed):
		return "This business already has an owner."
	default:
		return "This invitation link is invalid, expired, cancelled or already used. Ask AumKeeper for a new one."
	}
}

// maskEmail shows enough of an address for its owner to recognise it,
// without handing the whole address to anyone holding the link.
func maskEmail(e string) string {
	at := strings.LastIndex(e, "@")
	if at < 1 {
		return ""
	}
	return e[:1] + "•••" + e[at:]
}

func claimPage(w http.ResponseWriter, status int, view map[string]any) {
	var buf bytes.Buffer
	if err := claimTmpl.Execute(&buf, view); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

var ownerInviteTmpl = template.Must(template.New("o").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Owner invitation</title>` + prospectStyle + `
<h1>Owner invitation</h1><p class="note">AumKeeper does not email this invitation. You send the link to the owner yourself. They claim the business while signed in with the same email. <a href="/admin/prospects">Back</a></p>
{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
{{if .Link}}<p role="status"><strong>Link for {{.Created.Email}}</strong>, works until {{.Created.ExpiresAt.Format "Jan 2, 2006 3:04 PM MST"}}. It is shown only now.</p><p><input readonly value="{{.Link}}" aria-label="Claim link"></p>{{end}}
<h2>Invitations</h2><ul>{{range .Invites}}<li>{{.Email}} · made by {{.CreatedBy}} {{.CreatedAt.Format "Jan 2 3:04 PM"}} ·
{{if .ClaimedAt}}<strong>claimed</strong> {{.ClaimedAt.Format "Jan 2 3:04 PM"}}{{else if .RevokedAt}}cancelled{{else if $.Now.After .ExpiresAt}}expired{{else}}<strong>open</strong> until {{.ExpiresAt.Format "Jan 2 3:04 PM"}}{{end}}</li>{{else}}<li>None yet.</li>{{end}}</ul>
<form method="post" action="/admin/prospects/{{.ID}}/owner-invite"><label>Owner's email<input name="email" type="email" required maxlength="254" autocomplete="off"></label><button>Make invitation link</button></form>
<form method="post" action="/admin/prospects/{{.ID}}/owner-invite/revoke"><button>Cancel the open invitation</button></form>
</body></html>`))

var claimTmpl = template.Must(template.New("c").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Claim your business</title>` + prospectStyle + `
{{if .Business}}<h1>Claim {{.Business}}</h1>{{else}}<h1>Claim your business</h1>{{end}}
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
{{if .NeedSignIn}}<p>This invitation is for {{.For}}. <a href="/">Sign in with that email</a>, then open this link again. Don't create a new business: claiming brings you into the one already set up for you.</p>{{end}}
{{if .CanClaim}}<p>AumKeeper has set up {{.Business}} for you. When you claim it, you become its only owner and everything prepared stays as it is. Nothing is published and the store stays closed to orders until you turn them on.</p>
<form method="post" action="/claim"><input type="hidden" name="token" value="{{.Token}}"><button>Claim {{.Business}}</button></form>{{end}}
</body></html>`))
