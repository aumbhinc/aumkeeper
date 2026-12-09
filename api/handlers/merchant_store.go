package handlers

import (
	"errors"
	"html/template"
	"net/http"
	"strings"
	"strconv"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

var merchantStorePage = template.Must(template.New("merchant-store").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Online store | AumKeeper</title><style>body{font:16px system-ui;max-width:680px;margin:auto;padding:24px;color:#172033}label{display:block;margin:16px 0}input:not([type=checkbox]),textarea{display:block;width:100%;box-sizing:border-box;padding:10px}button{padding:12px 20px}a{color:#174b9a}</style></head><body><a href="/dashboard">Dashboard</a> · <a href="/products">Products</a> · <a href="/online-store/products">Online publishing</a><h1>Online store</h1><p>Choose how customers see your business.</p><form method="post"><label>Store name<input name="name" required maxlength="120" value="{{.DisplayName}}"></label><label>Store URL identifier<input name="slug" required maxlength="63" pattern="[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?" value="{{.Slug}}"></label><label>Public description<textarea name="description" maxlength="2000">{{.Description}}</textarea></label><label>Public contact email<input type="email" name="email" maxlength="254" value="{{.ContactEmail}}"></label><label><input type="checkbox" name="enabled" value="yes" {{if .Enabled}}checked{{end}}> Enable public catalog</label><button>Save settings</button></form>{{if .Enabled}}<p><a href="/shop/{{.Slug}}">View public catalog</a></p>{{end}}<p>Online checkout and custom domains are not available yet.</p></body></html>`))

func NewMerchantStoreHandler(db repository.CommerceDB) http.Handler {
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
			if err := repository.SaveStorefront(r.Context(), db, ws, s); err != nil {
				http.Error(w, "Settings could not be saved. Check the store name and choose an available URL identifier.", http.StatusBadRequest)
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
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = merchantStorePage.Execute(w, s)
	})
}

var publishingPage = template.Must(template.New("publishing").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Online publishing</title></head><body><nav><a href="/dashboard">Dashboard</a> · <a href="/online-store">Online Store</a> · <a href="/products">Products</a></nav><h1>Online publishing</h1><p>Manage products from your existing catalog. Prices are in cents.</p>{{range .Rows}}<form method="post" style="padding:16px;border-bottom:1px solid #ddd"><h2>{{.Name}}</h2><input type="hidden" name="id" value="{{.ID}}"><label>Price (cents) <input name="price" type="number" min="0" required value="{{.PriceCents}}"></label><label><input type="checkbox" name="published" {{if .Published}}checked{{end}}> Publish</label><label><input type="checkbox" name="pickup" {{if .Pickup}}checked{{end}}> Pickup</label><label><input type="checkbox" name="delivery" {{if .Delivery}}checked{{end}}> Delivery</label><label><input type="checkbox" name="shipping" {{if .Shipping}}checked{{end}}> Shipping</label><button>Save</button></form>{{else}}<p>No active products on this page.</p>{{end}}{{if .Next}}<a href="?after={{.Next}}">More products</a>{{end}}</body></html>`))

func NewPublishingHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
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
			id, e1 := strconv.Atoi(r.PostForm.Get("id"))
			price, e2 := strconv.ParseInt(r.PostForm.Get("price"), 10, 64)
			if e1 != nil || e2 != nil {
				http.Error(w, "Invalid product or price", http.StatusBadRequest)
				return
			}
			p := repository.OnlinePublishing{Published: r.PostForm.Get("published") == "on", PriceCents: price, Pickup: r.PostForm.Get("pickup") == "on", Delivery: r.PostForm.Get("delivery") == "on", Shipping: r.PostForm.Get("shipping") == "on"}
			if err := repository.SaveOnlinePublishing(r.Context(), db, ws, id, p); err != nil {
				http.Error(w, "Unable to save publishing settings", http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, "/online-store/products", http.StatusSeeOther)
			return
		}
		after := 0
		if raw := r.URL.Query().Get("after"); raw != "" {
			var err error
			after, err = strconv.Atoi(raw)
			if err != nil || after < 0 {
				http.Error(w, "Invalid page", http.StatusBadRequest)
				return
			}
		}
		rows, err := db.Query(r.Context(), `SELECT id,name,COALESCE((online_price*100)::bigint,0),online_published,online_pickup,online_delivery,online_shipping FROM products WHERE workspace_id=$1 AND status='active' AND id>$2 ORDER BY id LIMIT 100`, ws, after)
		if err != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		defer rows.Close()
		type row struct {
			ID   int
			Name string
			repository.OnlinePublishing
		}
		var view struct {
			Rows []row
			Next int
		}
		for rows.Next() {
			var p row
			if err := rows.Scan(&p.ID, &p.Name, &p.PriceCents, &p.Published, &p.Pickup, &p.Delivery, &p.Shipping); err != nil {
				http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
				return
			}
			view.Rows = append(view.Rows, p)
		}
		if rows.Err() != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		if len(view.Rows) == 100 {
			view.Next = view.Rows[99].ID
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = publishingPage.Execute(w, view)
	})
}
