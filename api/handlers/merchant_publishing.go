package handlers

import (
	"net/http"
	"strconv"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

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
			if e1 != nil || e2 != nil || id <= 0 || price < 0 || price > 999999999999 {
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
			Account render.AccountBar
			Rows    []row
			Next    int
		}
		view.Account = accountBar(acct)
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
		_ = commercePages.ExecuteTemplate(w, "publishing.html", view)
	})
}
