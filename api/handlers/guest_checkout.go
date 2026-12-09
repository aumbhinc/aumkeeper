package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

var guestCheckoutPage = template.Must(template.New("guest-checkout").Funcs(template.FuncMap{
	"money": func(cents int64) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) },
}).Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Pickup checkout</title></head><body><main style="max-width:640px;margin:auto;padding:24px;font:16px system-ui"><a href="/shop/{{.Slug}}/cart">Back to cart</a><h1>Pickup checkout</h1><p>Collect your order from {{.StoreName}}.</p><h2>Contact information</h2><fieldset disabled><label>Full name <input autocomplete="name"></label><p><label>Email <input type="email" autocomplete="email"></label></p><p><label>Phone <input type="tel" autocomplete="tel"></label></p></fieldset><h2>Order summary</h2>{{range .Lines}}<p>{{.Name}} × {{.Quantity}} — {{money .Total}}</p>{{end}}<strong>Merchandise subtotal: {{money .Subtotal}}</strong><p>Sales tax: {{money .Tax}}</p><p><strong>Total due at pickup: {{money .Total}}</strong></p>{{if .Quote}}<input type="hidden" name="quote" value="{{.Quote}}">{{end}}<button disabled>Place pickup order</button><p>Checkout is in preview. No contact information is collected and no order can be placed yet.</p></main></body></html>`))

// NewGuestCheckoutHandler previews pickup eligibility and current prices.
// Order submission remains disabled until the shared transaction path is ready.
func NewGuestCheckoutHandler(db repository.CommerceDB, signingKeys ...[]byte) http.Handler {
	var key []byte
	if len(signingKeys) == 1 {
		key = append([]byte(nil), signingKeys[0]...)
	}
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
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return
		}
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		items := readCartCookie(r, store.WorkspaceID)
		if len(items) == 0 {
			http.Redirect(w, r, "/shop/"+slug+"/cart", http.StatusSeeOther)
			return
		}
		view := struct {
			Slug      string
			StoreName string
			Lines     []cartLine
			Subtotal  int64
			Tax       int64
			Total     int64
			Quote     string
		}{Slug: slug, StoreName: store.DisplayName}
		for _, item := range items {
			line := cartLine{ID: item.ID, Quantity: item.Quantity}
			var stock int
			err := db.QueryRow(r.Context(), `SELECT p.name,(p.online_price*100)::bigint,p.stock_quantity FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND p.online_pickup`, slug, store.WorkspaceID, item.ID).Scan(&line.Name, &line.Price, &stock)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && stock < item.Quantity) {
				http.Error(w, "An item is not available for pickup in this quantity. Return to your cart.", http.StatusConflict)
				return
			}
			if err != nil {
				http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
				return
			}
			line.Total = line.Price * int64(line.Quantity)
			view.Subtotal += line.Total
			view.Lines = append(view.Lines, line)
		}
		var rate float64
		if err := db.QueryRow(r.Context(), `SELECT sales_tax_rate::float8 FROM workspaces WHERE id=$1`, store.WorkspaceID).Scan(&rate); err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return
		}
		if view.Subtotal > 999999999999 {
			http.Error(w, "Order exceeds checkout limit", http.StatusBadRequest)
			return
		}
		unitPrices := make([]int64, 0, len(view.Lines))
		prices := make([]domain.PriceLine, 0, len(view.Lines))
		for _, line := range view.Lines {
			unitPrices = append(unitPrices, line.Price)
			prices = append(prices, domain.PriceLine{UnitCents: line.Price, Quantity: line.Quantity})
		}
		_, totals, err := domain.PriceSale(prices, domain.Discount{}, rate, false)
		if err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return
		}
		view.Tax, view.Total = totals.Tax, totals.Total
		if len(key) >= 32 {
			view.Quote, err = signCheckoutQuote(key, checkoutQuote{WorkspaceID: store.WorkspaceID, Slug: slug, Items: items, Total: view.Total, UnitPrices: unitPrices, Tax: view.Tax}, time.Now())
			if err != nil {
				http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = guestCheckoutPage.Execute(w, view)
	})
}
