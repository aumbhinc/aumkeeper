package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// publishProblems are the reasons a product was not saved, by the key in
// ?problem= (#1347).
var publishProblems = map[string]string{
	"price": "Enter the online price as an amount, such as 6.99. Nothing was saved.",
	"offer": "Choose how customers buy it before you sell it online. Nothing was saved.",
	"free":  "Enter a price above zero, or choose “Ask for a quote” to show “Price on request”. Nothing was saved.",
	"age":   "This product is age-restricted, so it's sold in your store only and can't be shown online. Nothing was saved.",
	"check": "This looks like something customers may need to be old enough to buy. Open it to set its age limit, or to put it online if anyone can buy it. Nothing was saved.",
	"retry": "That couldn't be saved just now. Please try again.",
}

// publishProblem returns the owner to the list they were on with the reason
// a save was refused, at the product when there is one. It redirects, so
// reloading the page never sends the form again.
func publishProblem(w http.ResponseWriter, r *http.Request, key string, productID int) {
	q := url.Values{"problem": {key}}
	if after, err := strconv.Atoi(r.URL.Query().Get("after")); err == nil && after > 0 {
		q.Set("after", strconv.Itoa(after))
	}
	if r.URL.Query().Get("show") == "waiting" {
		q.Set("show", "waiting")
	}
	if productID > 0 {
		q.Set("product", strconv.Itoa(productID))
	}
	http.Redirect(w, r, "/online-store/products?"+q.Encode()+"#problem", http.StatusSeeOther)
}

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
			// The site-wide rule, which also accepts browsers that send only
			// Origin. Requiring Sec-Fetch-Site refused every save from Safari
			// before 16.4 (#144, #1347).
			if !httpsec.IsSameOrigin(r) {
				http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if err := r.ParseForm(); err != nil {
				formProblem(w, r, http.StatusBadRequest, "That didn't go through", "The form couldn't be read. Nothing was saved. Open the page again and try once more.")
				return
			}
			if a := r.PostForm.Get("action"); a == "picked" || a == "take-orders" {
				var ids []int
				for _, raw := range r.PostForm["pick"] {
					id, err := strconv.Atoi(raw)
					if err != nil || id <= 0 {
						formProblem(w, r, http.StatusBadRequest, "That didn't go through", "One of the products couldn't be found. Nothing was saved. Open the page again and choose from the list.")
						return
					}
					ids = append(ids, id)
				}
				if a == "take-orders" {
					// Priced items sold by quote only, that the owner ticked
					// (#1499). The page listed each one with its price.
					n, err := repository.TakeOrdersFor(r.Context(), db, ws, ids)
					if err != nil {
						log.Printf("❌ take orders for quote items workspace=%d: %v", ws, err)
						publishProblem(w, r, "retry", 0)
						return
					}
					http.Redirect(w, r, "/online-store/products?ordering="+strconv.FormatInt(n, 10), http.StatusSeeOther)
					return
				}
				if len(ids) == 0 {
					http.Redirect(w, r, "/online-store/products?show=waiting&none=1", http.StatusSeeOther)
					return
				}
				done, err := repository.PublishProducts(r.Context(), db, ws, ids)
				if err != nil {
					log.Printf("❌ publish chosen products workspace=%d: %v", ws, err)
					publishProblem(w, r, "retry", 0)
					return
				}
				http.Redirect(w, r, "/online-store/products?added="+strconv.FormatInt(done.Added, 10)+leftOutQuery(done.LeftOut), http.StatusSeeOther)
				return
			}
			if r.PostForm.Get("action") == "all" {
				done, err := repository.PublishCatalog(r.Context(), db, ws)
				if err != nil {
					log.Printf("❌ publish catalog workspace=%d: %v", ws, err)
					publishProblem(w, r, "retry", 0)
					return
				}
				http.Redirect(w, r, "/online-store/products?added="+strconv.FormatInt(done.Added, 10)+leftOutQuery(done.LeftOut), http.StatusSeeOther)
				return
			}
			id, e1 := strconv.Atoi(r.PostForm.Get("id"))
			dollars, ok := parseMoney(strings.TrimSpace(r.PostForm.Get("price")))
			if e1 != nil || id <= 0 {
				formProblem(w, r, http.StatusBadRequest, "That didn't go through", "That product couldn't be found. Nothing was saved. Open the page again and choose from the list.")
				return
			}
			if !ok || dollars < 0 || dollars > 9999999999 {
				publishProblem(w, r, "price", id)
				return
			}
			p := repository.OnlinePublishing{Published: r.PostForm.Get("published") == "on", PriceCents: domain.Cents(dollars), Pickup: r.PostForm.Get("pickup") == "on", Delivery: r.PostForm.Get("delivery") == "on", Shipping: r.PostForm.Get("shipping") == "on", Inquiry: r.PostForm.Get("inquiry") == "on"}
			if raw, sent := r.PostForm["mode"]; sent {
				// The choice on the page; the boxes above are what pages
				// opened before it existed send (#1499).
				var known bool
				if p, known = p.WithMode(strings.Join(raw, "")); !known {
					publishProblem(w, r, "offer", id)
					return
				}
				if p.Published && p.PriceCents == 0 && p.Mode() != repository.SellQuote {
					publishProblem(w, r, "free", id)
					return
				}
			}
			if p.Published && !p.Orderable() && !p.ShowOnly {
				publishProblem(w, r, "offer", id)
				return
			}
			if p.Published {
				// The question itself is on the product's own page (#1594).
				look, err := repository.AgeQuestion(r.Context(), db, ws, id)
				if err != nil {
					log.Printf("❌ age question workspace=%d product=%d: %v", ws, id, err)
					publishProblem(w, r, "retry", id)
					return
				}
				if look != "" {
					publishProblem(w, r, "check", id)
					return
				}
			}
			err := repository.SaveOnlinePublishing(r.Context(), db, ws, id, p)
			switch {
			case errors.Is(err, repository.ErrAgeRestrictedOnline):
				publishProblem(w, r, "age", id)
				return
			case errors.Is(err, pgx.ErrNoRows):
				formProblem(w, r, http.StatusBadRequest, "That didn't go through", "That product couldn't be found. Nothing was saved. Open the page again and choose from the list.")
				return
			case err != nil:
				log.Printf("❌ save online product workspace=%d product=%d: %v", ws, id, err)
				publishProblem(w, r, "retry", id)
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
			, p.category, p.brand, p.min_age IS NOT NULL FROM products p WHERE p.workspace_id=$1 AND p.status='active' AND p.id>$2
			AND (NOT $3 OR (NOT p.online_published AND p.min_age IS NULL AND COALESCE(NULLIF(p.online_price,0),p.price) > 0))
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
			Look   domain.AgeLook // see catalogCheck.Look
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
			// Problem is why the last save was refused, and ProblemID the
			// product it was about (0 when not one product).
			Problem   string
			ProblemID int
			// NewInquiries counts unanswered quote requests (#1192 WP06).
			NewInquiries int
			// CheckAge: Problem is about the product's missing age limit.
			CheckAge bool
			LeftOut  *leftOutView // after a bulk step that left some out
			// QuoteItems have a price but only take quote requests (#1499).
			QuoteItems []repository.PricedQuoteItem
			// QuoteLeftOut counts those not listed because they look like
			// tobacco, vapor or alcohol (#1594).
			QuoteLeftOut int
			// NowOrdering is how many the owner just switched to ordering;
			// PickupReady whether the store can take those orders.
			NowOrdering string
			PickupReady bool
		}
		view.WaitingOnly = waitingOnly
		view.Problem = publishProblems[r.URL.Query().Get("problem")]
		if n, err := strconv.Atoi(r.URL.Query().Get("product")); err == nil && n > 0 && view.Problem != "" {
			view.ProblemID = n
		}
		view.NoneChosen = waitingOnly && r.URL.Query().Get("none") == "1"
		view.Account = accountBar(acct)
		if n, err := strconv.Atoi(r.URL.Query().Get("added")); err == nil && n >= 0 {
			view.Added = strconv.Itoa(n)
		}
		view.CheckAge = r.URL.Query().Get("problem") == "check"
		if n, err := strconv.Atoi(r.URL.Query().Get("ordering")); err == nil && n >= 0 {
			view.NowOrdering = strconv.Itoa(n)
		}
		for rows.Next() {
			var p row
			var category, brand string
			var marked bool
			chk := catalogCheck{}
			if err := rows.Scan(&p.ID, &p.Name, &p.PriceCents, &p.Published, &p.Pickup, &p.Delivery, &p.Shipping, &p.Inquiry,
				&chk.Stock, &chk.HasPhoto, &chk.SameName, &category, &brand, &marked); err != nil {
				http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
				return
			}
			chk.ID, chk.PriceCents, chk.Published, chk.Pickup, chk.Inquiry = p.ID, int64(p.PriceCents), p.Published, p.Pickup, p.Inquiry
			if !p.Published && !marked {
				p.Look = domain.LooksAgeRestricted(p.Name, category, brand)
				chk.Look = p.Look
			}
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
		if err := db.QueryRow(r.Context(), `SELECT count(*) FROM products WHERE workspace_id=$1 AND status='active' AND NOT online_published AND min_age IS NULL AND COALESCE(NULLIF(online_price,0),price) > 0`, ws).Scan(&view.Waiting); err != nil {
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
		view.PickupReady = err == nil && sf.PickupLocationReady()
		view.StoreIssues = storeIssues(storeCheck{Exists: err == nil, LegacyPickup: sf.LegacyPickup, PickupPaused: sf.PickupPaused,
			Address: sf.PickupAddress, Phone: sf.PublicPhone, Email: sf.ContactEmail})
		// The same rules as catalogIssues, over the whole list: blocked when
		// there is no price; otherwise warned for a shared name, no stock,
		// no photo or a product customers can only look at.
		// An item that takes quote requests (#1192 WP06) needs neither a
		// price nor pickup, and its stock is not counted.
		if err := db.QueryRow(r.Context(), `WITH c AS (
			SELECT (NOT p.online_inquiry AND COALESCE(NULLIF(p.online_price,0),p.price) <= 0) AS blocked,
				((p.online_published AND NOT p.online_pickup AND NOT p.online_inquiry)
				 OR (p.stock_quantity <= 0 AND NOT (p.online_inquiry AND NOT p.online_pickup))
				 OR NOT EXISTS (SELECT 1 FROM product_images i WHERE i.product_id=p.id)
				 OR EXISTS (SELECT 1 FROM products d WHERE d.workspace_id=p.workspace_id AND d.status='active' AND d.id<>p.id AND lower(btrim(d.name))=lower(btrim(p.name)))) AS doubtful
			FROM products p WHERE p.workspace_id=$1 AND p.status='active'
			AND (NOT $2 OR (NOT p.online_published AND p.min_age IS NULL AND COALESCE(NULLIF(p.online_price,0),p.price) > 0)))
			SELECT count(*) FILTER (WHERE blocked), count(*) FILTER (WHERE NOT blocked AND doubtful) FROM c`, ws, waitingOnly).Scan(&view.Blocked, &view.Warned); err != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		// The count is a reminder; the page works without it.
		view.NewInquiries, _ = repository.CountNewServiceInquiries(r.Context(), db, ws)
		if r.URL.Query().Get("left") == "1" {
			view.LeftOut = loadLeftOut(r, db, ws, false)
		}
		if view.QuoteItems, view.QuoteLeftOut, err = repository.PricedQuoteItems(r.Context(), db, ws); err != nil {
			// The rest of the page works without the offer.
			log.Printf("❌ priced quote items workspace=%d: %v", ws, err)
			view.QuoteItems, view.QuoteLeftOut = nil, 0
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = commercePages.ExecuteTemplate(w, "publishing.html", view)
	})
}
