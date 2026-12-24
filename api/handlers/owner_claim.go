package handlers

import (
	"bytes"
	"errors"
	"html/template"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/services"
)

// NewOwnerClaimHandler serves the owner claim page (#869):
//
//	GET  /claim/{token}  shows the business and asks to confirm (opening the link changes nothing)
//	POST /claim/{token}  atomically makes the emailed person the owner and signs them in
//
// Every bad token gets the same page and status.
func NewOwnerClaimHandler(svc *services.OwnerClaimService, baseURL string, dev bool) http.Handler {
	limit := NewRateLimiter(30, time.Minute) // in memory: no client IPs are persisted
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// Never the path, which holds the token. Not no-referrer: under it
		// browsers send "Origin: null" with the form, and one that sends no
		// Sec-Fetch-Site is then refused as another site (#1357).
		w.Header().Set("Referrer-Policy", "strict-origin")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		if svc == nil || (r.Method != http.MethodGet && r.Method != http.MethodPost) {
			http.NotFound(w, r)
			return
		}
		if !limit.Allow(clientIP(r)) {
			http.Error(w, "Too many requests", http.StatusTooManyRequests)
			return
		}
		token := r.PathValue("token")
		if r.Method == http.MethodGet {
			name, err := svc.Details(r.Context(), token)
			if err != nil {
				claimBad(w, err)
				return
			}
			claimPage(w, http.StatusOK, claimTmpl, map[string]any{"Name": name, "Token": token})
			return
		}
		// Also accepts browsers that send only Origin (Safari before 16.4, #1357).
		// Accepting needs no session cookie, so unlike the signed-in forms a
		// post with neither Origin nor Sec-Fetch-Site is refused: another site
		// could otherwise sign a visitor in to a business (review of #1361).
		if !guestCheckoutSameOrigin(r) {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		session, acct, err := svc.Accept(r.Context(), token)
		switch {
		case err == nil:
		case errors.Is(err, services.ErrAlreadyMember):
			claimPage(w, http.StatusConflict, claimMsgTmpl, "This email already belongs to a business, so it cannot own another one yet. Nothing was changed.")
			return
		default:
			claimBad(w, err)
			return
		}
		setSessionCookie(w, session, secureCookies(baseURL, dev))
		log.Printf("🤝 owner claim: user id=%d now owns workspace id=%d", acct.User.ID, acct.Workspace.ID)
		http.Redirect(w, r, "/dashboard?joined=1", http.StatusSeeOther)
	})
}

func claimBad(w http.ResponseWriter, err error) {
	if !errors.Is(err, services.ErrClaimInvalid) {
		log.Println("❌ owner claim:", err)
		claimPage(w, http.StatusServiceUnavailable, claimMsgTmpl, "Something went wrong. Please try again.")
		return
	}
	claimPage(w, http.StatusNotFound, claimMsgTmpl, "This link is invalid, expired or already used.")
}

func claimPage(w http.ResponseWriter, status int, t *template.Template, data any) {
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

var claimHead = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Claim your business</title>` + prospectStyle

var claimTmpl = template.Must(template.New("c").Parse(claimHead + `
<h1>Claim {{.Name}}</h1>
<p>You are about to become the owner of this business on AumKeeper. Its menu, hours and details stay as prepared. Nothing goes live until you turn it on.</p>
<form method="post" action="/claim/{{.Token}}"><button>Confirm and become the owner</button></form></body></html>`))

var claimMsgTmpl = template.Must(template.New("m").Parse(claimHead + `<h1>Claim your business</h1><p role="alert">{{.}}</p></body></html>`))
