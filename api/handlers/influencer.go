package handlers

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewInfluencerHandler is Aum Influencer registration (#1209, AI01-1) for
// the signed-in person, whether or not they have a business. It reads and
// writes only that person's own rows. Nothing here is public: there is no
// directory, and no credential is shown as verified unless a platform admin
// recorded a verification.
//
//	GET  /influencer                            registration and credentials
//	POST /influencer                            register or update details
//	POST /influencer/withdraw                   withdraw the registration
//	POST /influencer/credentials                declare a credential
//	POST /influencer/credentials/{id}/remove    remove one of their own
func NewInfluencerHandler(pool *pgxpool.Pool) http.Handler {
	return InfluencerHandler{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || pool == nil || acct.User.ID <= 0 || acct.IsStore() {
			http.NotFound(w, r)
			return
		}
		uid := acct.User.ID
		if r.Method == http.MethodGet && r.URL.Path == "/influencer" {
			inf, err := repository.GetInfluencer(r.Context(), pool, uid)
			registered := err == nil
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				log.Println("❌ influencer read:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			prospectPage(w, influencerTmpl, map[string]any{
				"Registered": registered, "Inf": inf, "Now": time.Now(), "Msg": r.URL.Query().Get("msg"),
				"Classes": domain.Classifications, "Kinds": domain.CredentialKinds,
				"Max": domain.MaxCredentials, "Name": "Aum Influencer", "Tagline": "Influence through value creation.", // domain.InfluencerName/Tagline once #1200 lands
			})
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		back := func(msg string) {
			http.Redirect(w, r, "/influencer?msg="+url.QueryEscape(msg), http.StatusSeeOther)
		}
		ctx := r.Context()
		switch {
		case r.URL.Path == "/influencer":
			err := repository.SaveInfluencer(ctx, pool, uid, domain.InfluencerInput{
				DisplayName:    r.PostForm.Get("display_name"),
				Classification: domain.Classification(r.PostForm.Get("classification")),
				Summary:        r.PostForm.Get("summary"),
			})
			if errors.Is(err, domain.ErrInvalidInfluencer) {
				back("Check your name (up to 120 characters), choose a classification, and keep the summary under 2,000 characters. Nothing was saved.")
				return
			}
			if err != nil {
				log.Println("❌ influencer save:", err)
				back("Could not save just now. Nothing was changed.")
				return
			}
			back("Saved.")
		case r.URL.Path == "/influencer/withdraw":
			if err := repository.WithdrawInfluencer(ctx, pool, uid); err != nil && !errors.Is(err, repository.ErrNotFound) {
				log.Println("❌ influencer withdraw:", err)
				back("Could not withdraw just now.")
				return
			}
			back("Registration withdrawn. Your credentials and their history are kept; save your details again to return.")
		case r.URL.Path == "/influencer/credentials":
			in := domain.CredentialInput{
				Kind: domain.CredentialKind(r.PostForm.Get("kind")), Title: r.PostForm.Get("title"),
				Issuer: r.PostForm.Get("issuer"), Region: r.PostForm.Get("region"),
			}
			if v := r.PostForm.Get("expires_on"); v != "" {
				d, err := time.Parse("2006-01-02", v)
				if err != nil {
					back("Use a valid expiry date. Nothing was saved.")
					return
				}
				in.ExpiresOn = &d
			}
			_, err := repository.AddCredential(ctx, pool, uid, in)
			switch {
			case errors.Is(err, domain.ErrInvalidInfluencer):
				back("Choose a type and give the credential a name (up to 160 characters). Nothing was saved.")
			case errors.Is(err, repository.ErrNotFound):
				back("Register first, then add credentials.")
			case errors.Is(err, repository.ErrTooManyCredentials):
				back("You already have the most credentials allowed. Remove one first.")
			case err != nil:
				log.Println("❌ influencer credential add:", err)
				back("Could not save just now. Nothing was changed.")
			default:
				back("Credential added. It shows as unverified until AumKeeper checks it.")
			}
		case r.PathValue("id") != "":
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 {
				http.NotFound(w, r)
				return
			}
			if err := repository.RemoveCredential(ctx, pool, uid, id); err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					http.NotFound(w, r)
					return
				}
				log.Println("❌ influencer credential remove:", err)
				back("Could not remove just now.")
				return
			}
			back("Credential removed.")
		default:
			http.NotFound(w, r)
		}
	})}
}

// InfluencerHandler serves a person's own Aum Influencer registration
// (NewInfluencerHandler). It is named so docs/action-coverage.json can
// point at it.
type InfluencerHandler struct{ http.Handler }

// AdminInfluencersHandler serves staff verification of Aum Influencer
// credentials (NewAdminInfluencersHandler).
type AdminInfluencersHandler struct{ http.Handler }

// NewAdminInfluencersHandler lets AumKeeper staff (ADMIN_EMAILS) review Aum
// Influencer registrations and record how each credential was checked
// (#1209). Everyone else gets 404. Verification rows are only added, never
// changed, so the record of who verified what, when and how is kept.
//
//	GET  /admin/influencers                          registrations and credentials
//	POST /admin/influencers/credentials/{id}/verify  record an outcome and method
func NewAdminInfluencersHandler(pool *pgxpool.Pool, isAdmin func(email string) bool) http.Handler {
	return AdminInfluencersHandler{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || isAdmin == nil || pool == nil || !isAdmin(acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/admin/influencers" {
			list, err := repository.ListInfluencersForAdmin(r.Context(), pool)
			if err != nil {
				log.Println("❌ admin influencers:", err)
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			prospectPage(w, adminInfluencersTmpl, map[string]any{"Rows": list, "Now": time.Now(), "Msg": r.URL.Query().Get("msg")})
			return
		}
		if r.Method != http.MethodPost || r.PathValue("id") == "" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		msg := "Recorded."
		err = repository.RecordVerification(r.Context(), pool, acct.User.Email, id, r.PostForm.Get("outcome"), r.PostForm.Get("method"))
		switch {
		case errors.Is(err, domain.ErrInvalidInfluencer):
			msg = "Choose an outcome and say how it was checked (up to 500 characters). Nothing was recorded."
		case errors.Is(err, repository.ErrNotFound):
			msg = "That credential no longer exists. Nothing was recorded."
		case err != nil:
			log.Println("❌ admin influencer verify:", err)
			msg = "Could not record just now."
		}
		http.Redirect(w, r, "/admin/influencers?msg="+url.QueryEscape(msg), http.StatusSeeOther)
	})}
}

var influencerFuncs = template.FuncMap{
	"status": func(c domain.Credential, now time.Time) string { return c.StatusLabel(now) },
	"isVerified": func(c domain.Credential, now time.Time) bool {
		return c.Status(now) == domain.CredentialVerified
	},
}

var influencerTmpl = template.Must(template.New("i").Funcs(influencerFuncs).Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>{{.Name}}</title>` + prospectStyle + `
<h1>{{.Name}}</h1><p class="note">{{.Tagline}} Influence here is earned by the value you create for businesses, never by followers or popularity.</p>
{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
{{if and .Registered .Inf.Active}}<p>You are registered as <strong>{{.Inf.Classification.Label}}</strong>.</p>{{else if .Registered}}<p>Your registration is withdrawn. Save your details to register again.</p>{{else}}<p>Register to offer your professional skills to AumKeeper businesses. Your registration is private: there is no public listing yet, and businesses choose who to work with.</p>{{end}}
<h2>Your details</h2><form method="post" action="/influencer">
<label>Name shown to businesses<input name="display_name" required maxlength="120" value="{{.Inf.DisplayName}}"></label>
<label>Classification<select name="classification" required>{{$cur := .Inf.Classification}}{{range .Classes}}<option value="{{.}}"{{if eq . $cur}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<label>What you help businesses with<textarea name="summary" maxlength="2000" rows="4" style="width:100%;font:inherit">{{.Inf.Summary}}</textarea></label>
<button>{{if .Registered}}Save{{else}}Register{{end}}</button></form>
{{if and .Registered .Inf.Active}}
<h2>Credentials</h2>
<p class="note">Credentials you add show as unverified until AumKeeper records how each was checked. Do not enter licence numbers, Social Security numbers or ID numbers.</p>
<ul>{{range .Inf.Credentials}}<li><strong>{{.Title}}</strong> · {{.Kind.Label}}{{if .Issuer}} · {{.Issuer}}{{end}}{{if .Region}} · {{.Region}}{{end}}{{if .ExpiresOn}} · expires {{.ExpiresOn.Format "2006-01-02"}}{{end}}
— <em>{{status . $.Now}}</em>
<form method="post" action="/influencer/credentials/{{.ID}}/remove"><button>Remove</button></form></li>{{else}}<li>None yet.</li>{{end}}</ul>
{{if lt (len .Inf.Credentials) .Max}}<h3>Add a credential</h3><form method="post" action="/influencer/credentials">
<label>Type<select name="kind" required>{{range .Kinds}}<option value="{{.}}">{{.Label}}</option>{{end}}</select></label>
<label>Name of the credential<input name="title" required maxlength="160" placeholder="Certified Public Accountant"></label>
<label>Issued by<input name="issuer" maxlength="160"></label>
<label>State or region<input name="region" maxlength="80"></label>
<label>Expires (optional)<input type="date" name="expires_on"></label>
<button>Add credential</button></form>{{end}}
<h2>Withdraw</h2><form method="post" action="/influencer/withdraw"><button>Withdraw my registration</button></form>
{{end}}
<p><a href="/">Back</a></p></body></html>`))

var adminInfluencersTmpl = template.Must(template.New("a").Funcs(influencerFuncs).Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Aum Influencers</title>` + prospectStyle + `
<h1>Aum Influencers</h1><p class="note">Private. Record how each credential was checked; every outcome is kept. Mark verified only with evidence from the issuer. <a href="/admin">Back to admin</a></p>
{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
<ul>{{range .Rows}}<li><strong>{{.DisplayName}}</strong> · {{.Classification.Label}} · {{.Email}}{{if not .Active}} · <em>withdrawn</em>{{end}} · registered {{.CreatedAt.Format "2006-01-02"}}
<ul>{{range .Credentials}}<li>{{.Title}} · {{.Kind.Label}}{{if .Issuer}} · {{.Issuer}}{{end}}{{if .Region}} · {{.Region}}{{end}}{{if .ExpiresOn}} · expires {{.ExpiresOn.Format "2006-01-02"}}{{end}} — <em>{{status . $.Now}}</em>{{if .LastBy}} ({{.LastMethod}}; {{.LastBy}}{{if .LastAt}}, {{.LastAt.Format "2006-01-02"}}{{end}}){{end}}
<form method="post" action="/admin/influencers/credentials/{{.ID}}/verify">
<label>Outcome<select name="outcome"><option value="verified">Verified</option><option value="rejected">Could not confirm</option><option value="revoked">Withdraw verification</option></select></label>
<label>How it was checked<input name="method" required maxlength="500" placeholder="Issuer's public licence lookup, 20 Dec 2026"></label>
<button>Record</button></form></li>{{else}}<li>No credentials.</li>{{end}}</ul></li>{{else}}<li>No registrations yet.</li>{{end}}</ul>
</body></html>`))
