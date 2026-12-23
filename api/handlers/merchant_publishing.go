package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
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
			if r.PostForm.Get("action") == "picked" {
				var ids []int
				for _, raw := range r.PostForm["pick"] {
					id, err := strconv.Atoi(raw)
					if err != nil || id <= 0 {
						http.Error(w, "Invalid product", http.StatusBadRequest)
						return
					}
					ids = append(ids, id)
				}
				if len(ids) == 0 {
					http.Redirect(w, r, "/online-store/products?show=waiting&none=1", http.StatusSeeOther)
					return
				}
				added, err := repository.PublishProducts(r.Context(), db, ws, ids)
				if err != nil {
					log.Printf("❌ publish chosen products workspace=%d: %v", ws, err)
					http.Error(w, "Unable to add those products. Please try again.", http.StatusServiceUnavailable)
					return
				}
				http.Redirect(w, r, "/online-store/products?added="+strconv.FormatInt(added, 10), http.StatusSeeOther)
				return
			}
			if r.PostForm.Get("action") == "all" {
				added, err := repository.PublishCatalog(r.Context(), db, ws)
				if err != nil {
					log.Printf("❌ publish catalog workspace=%d: %v", ws, err)
					http.Error(w, "Unable to add your products. Please try again.", http.StatusServiceUnavailable)
					return
				}
				http.Redirect(w, r, "/online-store/products?added="+strconv.FormatInt(added, 10), http.StatusSeeOther)
				return
			}
			id, e1 := strconv.Atoi(r.PostForm.Get("id"))
			typed, err := typedMoney(r, r.PostForm.Get("price"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			dollars, ok := parseMoney(strings.TrimSpace(typed))
			if e1 != nil || !ok || id <= 0 || dollars > 9999999999 {
				http.Error(w, "Invalid product or price", http.StatusBadRequest)
				return
			}
			p := repository.OnlinePublishing{Published: r.PostForm.Get("published") == "on", PriceCents: domain.Cents(dollars), Pickup: r.PostForm.Get("pickup") == "on", Delivery: r.PostForm.Get("delivery") == "on", Shipping: r.PostForm.Get("shipping") == "on", Inquiry: r.PostForm.Get("inquiry") == "on"}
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
		// ?show=waiting lists only what "Sell all online" would add, so the
		// owner can review that subset first.
		waitingOnly := r.URL.Query().Get("show") == "waiting"
		rows, err := db.Query(r.Context(), `SELECT p.id,p.name,(COALESCE(NULLIF(p.online_price,0),p.price)*100)::bigint,p.online_published,p.online_pickup,p.online_delivery,p.online_shipping,p.online_inquiry,
			p.stock_quantity, EXISTS (SELECT 1 FROM product_images i WHERE i.product_id=p.id),
			(SELECT count(*) FROM products d WHERE d.workspace_id=p.workspace_id AND d.status='active' AND d.id<>p.id AND lower(btrim(d.name))=lower(btrim(p.name)))
			FROM products p WHERE p.workspace_id=$1 AND p.status='active' AND p.id>$2
			AND (NOT $3 OR (NOT p.online_published AND COALESCE(NULLIF(p.online_price,0),p.price) > 0))
			ORDER BY p.id LIMIT 100`, ws, after, waitingOnly)
		if err != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		defer rows.Close()
		type row struct {
			ID   int
			Name string
			repository.OnlinePublishing
			Issues []catalogIssue
		}
		var view struct {
			Account render.AccountBar
			Rows    []row
			Next    int
			Waiting int // priced products not yet online
			Added   string
			Open    bool // the public catalog is switched on
			// StoreIssues are gaps in the store itself (pickup, contact
			// details), shown apart from the per-product issues.
			StoreIssues []catalogIssue
			// Blocked and Warned count products with issues in the whole
			// list being reviewed (all products, or those not yet online),
			// not just this page.
			Blocked, Warned int
			WaitingOnly     bool
			// NoneChosen: "Sell the chosen ones" was sent with none ticked.
			NoneChosen bool
			// NewInquiries counts unanswered quote requests (#1192 WP06).
			NewInquiries int
		}
		view.WaitingOnly = waitingOnly
		view.NoneChosen = waitingOnly && r.URL.Query().Get("none") == "1"
		view.Account = accountBar(acct)
		if n, err := strconv.Atoi(r.URL.Query().Get("added")); err == nil && n >= 0 {
			view.Added = strconv.Itoa(n)
		}
		for rows.Next() {
			var p row
			chk := catalogCheck{}
			if err := rows.Scan(&p.ID, &p.Name, &p.PriceCents, &p.Published, &p.Pickup, &p.Delivery, &p.Shipping, &p.Inquiry,
				&chk.Stock, &chk.HasPhoto, &chk.SameName); err != nil {
				http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
				return
			}
			chk.ID, chk.PriceCents, chk.Published, chk.Pickup, chk.Inquiry = p.ID, int64(p.PriceCents), p.Published, p.Pickup, p.Inquiry
			p.Issues = catalogIssues(chk)
			view.Rows = append(view.Rows, p)
		}
		if rows.Err() != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		if len(view.Rows) == 100 {
			view.Next = view.Rows[99].ID
		}
		rows.Close()
		if err := db.QueryRow(r.Context(), `SELECT count(*) FROM products WHERE workspace_id=$1 AND status='active' AND NOT online_published AND COALESCE(NULLIF(online_price,0),price) > 0`, ws).Scan(&view.Waiting); err != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		// The store's own details, for this workspace only.
		sf, err := repository.OwnerStorefront(r.Context(), db, ws)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		view.Open = err == nil && sf.Enabled
		view.StoreIssues = storeIssues(storeCheck{Exists: err == nil, LegacyPickup: sf.LegacyPickup, PickupPaused: sf.PickupPaused,
			Address: sf.PickupAddress, Phone: sf.PublicPhone, Email: sf.ContactEmail})
		// The same rules as catalogIssues, over the whole list: blocked when
		// there is no price or a published product is not offered for
		// pickup; otherwise warned for a shared name, no stock or no photo.
		// An item that takes quote requests (#1192 WP06) needs neither a
		// price nor pickup, and its stock is not counted.
		if err := db.QueryRow(r.Context(), `WITH c AS (
			SELECT (NOT p.online_inquiry AND (COALESCE(NULLIF(p.online_price,0),p.price) <= 0 OR (p.online_published AND NOT p.online_pickup))) AS blocked,
				((p.stock_quantity <= 0 AND NOT (p.online_inquiry AND NOT p.online_pickup))
				 OR NOT EXISTS (SELECT 1 FROM product_images i WHERE i.product_id=p.id)
				 OR EXISTS (SELECT 1 FROM products d WHERE d.workspace_id=p.workspace_id AND d.status='active' AND d.id<>p.id AND lower(btrim(d.name))=lower(btrim(p.name)))) AS doubtful
			FROM products p WHERE p.workspace_id=$1 AND p.status='active'
			AND (NOT $2 OR (NOT p.online_published AND COALESCE(NULLIF(p.online_price,0),p.price) > 0)))
			SELECT count(*) FILTER (WHERE blocked), count(*) FILTER (WHERE NOT blocked AND doubtful) FROM c`, ws, waitingOnly).Scan(&view.Blocked, &view.Warned); err != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		// The count is a reminder; the page works without it.
		view.NewInquiries, _ = repository.CountNewServiceInquiries(r.Context(), db, ws)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = commercePages.ExecuteTemplate(w, "publishing.html", view)
	})
}
