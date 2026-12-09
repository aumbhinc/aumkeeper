package handlers

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"regexp"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var merchantStorePage = template.Must(template.New("merchant-store").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Online store | AumKeeper</title><style>body{font:16px system-ui;max-width:680px;margin:auto;padding:24px;color:#172033}label{display:block;margin:16px 0}input:not([type=checkbox]),textarea{display:block;width:100%;box-sizing:border-box;padding:10px}button{padding:12px 20px}a{color:#174b9a}</style></head><body><a href="/dashboard">{{.Account.WorkspaceName}}</a> · <span style="overflow-wrap:anywhere">{{.Account.Email}}</span> · <a href="/products">Products</a><h1>Online store</h1><p><a href="/online-store/products">Manage online products</a></p><p>Choose how customers see your business.</p><form method="post"><label>Store name<input name="name" required maxlength="120" value="{{.DisplayName}}"></label><label>Store URL identifier<input name="slug" required maxlength="63" pattern="[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?" value="{{.Slug}}"></label><label>Public description<textarea name="description" maxlength="2000">{{.Description}}</textarea></label><label>Public contact email<input type="email" name="email" maxlength="254" value="{{.ContactEmail}}"></label><label><input type="checkbox" name="enabled" value="yes" {{if .Enabled}}checked{{end}}> Enable public catalog</label><button>Save settings</button></form>{{if .Enabled}}<h2>Customer experience</h2><p><a href="{{.StoreURL}}">Open online storefront</a></p><p><a href="{{.StoreURL}}/cart">View shopping cart</a></p><p><a href="{{.StoreURL}}/cart/checkout">Preview pickup checkout</a> (add products to your cart first)</p>{{else}}<p>Save and enable your public catalog to preview the customer experience.</p>{{end}}<p>Order submission, online payments and custom domains are not available yet.</p></body></html>`))

func NewMerchantStoreHandler(db repository.CommerceDB, shopDomain string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		if !ok || !acct.CanManageTeam() || workspaceID(r) <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		ws := workspaceID(r)
		if r.Method == http.MethodPost {
			// Require browser same-origin form submission; reject missing origin metadata.
			if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
				http.Error(w, "Invalid request origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			s := repository.Storefront{WorkspaceID: ws, Slug: strings.TrimSpace(r.PostForm.Get("slug")), DisplayName: strings.TrimSpace(r.PostForm.Get("name")), Description: r.PostForm.Get("description"), ContactEmail: strings.TrimSpace(r.PostForm.Get("email")), Enabled: r.PostForm.Get("enabled") == "yes"}
			s.Slug = strings.ToLower(s.Slug)
			if s.DisplayName == "" || !regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$").MatchString(s.Slug) {
				http.Error(w, "Enter a store name and a URL identifier using lowercase letters, numbers or hyphens.", http.StatusBadRequest)
				return
			}
			if err := repository.SaveStorefront(r.Context(), db, ws, s); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					log.Printf("storefront save failed workspace=%d sqlstate=%s constraint=%s", ws, pgErr.Code, pgErr.ConstraintName)
					switch pgErr.Code {
					case "23505":
						http.Error(w, "This URL identifier is already in use. Choose another.", http.StatusConflict)
						return
					case "23514":
						http.Error(w, "Store settings violate a field limit or use a reserved URL identifier.", http.StatusBadRequest)
						return
					}
				} else {
					log.Printf("storefront save failed workspace=%d error_type=%T", ws, err)
				}
				http.Error(w, "Store settings are temporarily unavailable. Please try again or contact support.", http.StatusServiceUnavailable)
				return
			}
			http.Redirect(w, r, "/online-store", http.StatusSeeOther)
			return
		}
		s := repository.Storefront{WorkspaceID: ws}
		err := db.QueryRow(r.Context(), `SELECT slug,display_name,description,contact_email,enabled FROM storefronts WHERE workspace_id=$1`, ws).Scan(&s.Slug, &s.DisplayName, &s.Description, &s.ContactEmail, &s.Enabled)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
			return
		}
		storeURL := "/shop/" + s.Slug
		if shopDomain != "" && s.Enabled {
			storeURL = "https://" + s.Slug + "." + shopDomain + storeURL
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = merchantStorePage.Execute(w, struct {
			Account  render.AccountBar
			StoreURL string
			repository.Storefront
		}{Account: accountBar(acct), StoreURL: storeURL, Storefront: s})
	})
}
