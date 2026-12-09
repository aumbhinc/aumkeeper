package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

var storefrontPage = template.Must(template.New("storefront").Funcs(template.FuncMap{
	"money": func(cents int64) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Store.DisplayName}} | Online store</title>
<style>body{font:16px system-ui,sans-serif;color:#172033;background:#f8fafc;margin:0}main{max-width:1050px;margin:auto;padding:24px}h1{font-size:2rem}section{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:16px}article{background:white;border:1px solid #dce2ea;border-radius:12px;padding:20px;overflow-wrap:anywhere}article h2{font-size:1.1rem}a{color:#174b9a}footer{margin-top:40px;font-size:14px}</style>
</head><body><main><header><h1>{{.Store.DisplayName}}</h1><p>{{.Store.Description}}</p></header>
<p><a href="/shop/{{.Store.Slug}}/cart">View cart</a></p><h2>Shop our products</h2><p>Browse our catalog. Online checkout is not available yet.</p>
<form method="post" action="/shop/{{.Store.Slug}}/cart"><section>{{range .Products}}<article><small>{{.Category}}</small><h2>{{.Name}}</h2><p>{{.Description}}</p><strong>{{money .PriceCents}}</strong><p>{{if .Pickup}}Pickup · {{end}}{{if .Delivery}}Local delivery · {{end}}{{if .Shipping}}Shipping{{end}}</p><label>Quantity <input type="number" name="qty_{{.ID}}" min="0" max="100" value="0"></label></article>{{else}}<p>No products are currently published.</p>{{end}}</section><button>Review cart</button></form>
{{if .Next}}<p><a href="?after={{.Next}}">More products</a></p>{{end}}
{{if .Store.ContactEmail}}<p>Contact: {{.Store.ContactEmail}}</p>{{end}}
<footer>Powered by <a href="https://aumkeeper.com">AumKeeper</a></footer></main></body></html>`))

func NewPublicStorefrontHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if db == nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		after := 0
		if raw := r.URL.Query().Get("after"); raw != "" {
			after, err = strconv.Atoi(raw)
			if err != nil || after < 0 {
				http.Error(w, "Invalid page", http.StatusBadRequest)
				return
			}
		}
		products, err := repository.PublicCatalog(r.Context(), db, store, after)
		if err != nil {
			http.Error(w, "Catalog temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := struct {
			Store    repository.Storefront
			Products []repository.PublicProduct
			Next     int
		}{Store: store, Products: products}
		if len(products) == 100 {
			view.Next = products[len(products)-1].ID
		}
		var buf bytes.Buffer
		if err := storefrontPage.Execute(&buf, view); err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(buf.Bytes())
	})
}
