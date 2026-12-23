package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewOwnerActivationHandler is the owner's "Review your business" page
// (#870, owners only, 404 for everyone else):
//
//	GET  /review-business           items, reference prices, price inputs, activation
//	POST /review-business/prices    save the owner's own selling prices
//	POST /review-business/activate  publish priced items and turn the store on
func NewOwnerActivationHandler(pool *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		if !ok || pool == nil || acct.Workspace == nil || acct.Role != domain.RoleOwner {
			http.NotFound(w, r)
			return
		}
		ws := acct.Workspace.ID
		if r.Method == http.MethodPost && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/review-business":
			items, live, err := repository.ReviewItems(r.Context(), pool, ws)
			if errors.Is(err, repository.ErrNotProspect) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			rows := make([]map[string]any, len(items))
			for i, it := range items {
				row := map[string]any{"ID": it.ProductID, "Name": it.Name, "Category": it.Category, "Published": it.Published, "Price": "", "Ref": "none"}
				if it.RefCents != nil {
					row["Ref"] = fmt.Sprintf("$%d.%02d", *it.RefCents/100, *it.RefCents%100)
				}
				if it.PriceCents > 0 {
					row["Price"] = fmt.Sprintf("%d.%02d", it.PriceCents/100, it.PriceCents%100)
				}
				rows[i] = row
			}
			prospectPage(w, reviewTmpl, map[string]any{"Items": rows, "Live": live, "Msg": r.URL.Query().Get("msg"), "Name": acct.Workspace.Name})
		case r.Method == http.MethodPost && r.URL.Path == "/review-business/prices":
			r.Body = http.MaxBytesReader(w, r.Body, 65536)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			prices := map[int]int64{}
			for k, v := range r.PostForm {
				id, found := strings.CutPrefix(k, "price-")
				n, err := strconv.Atoi(id)
				if !found || err != nil || len(v) == 0 || strings.TrimSpace(v[0]) == "" {
					continue
				}
				typed, err := typedMoney(r, v[0])
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				c, ok := parseReferencePrice(typed)
				if !ok || c == nil || *c <= 0 {
					http.Error(w, "Prices must be numbers above zero, such as 12.50", http.StatusBadRequest)
					return
				}
				prices[n] = *c
			}
			_, err := repository.SetOwnerPrices(r.Context(), pool, acct.User.ID, acct.User.Email, ws, prices)
			activationDone(w, r, err, "prices-saved")
		case r.Method == http.MethodPost && r.URL.Path == "/review-business/activate":
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil || r.PostForm.Get("confirm") != "yes" {
				http.Error(w, "Tick the box to confirm", http.StatusBadRequest)
				return
			}
			_, err := repository.ActivateStore(r.Context(), pool, acct.User.ID, acct.User.Email, ws)
			activationDone(w, r, err, "online-ordering-on")
		default:
			http.NotFound(w, r)
		}
	})
}

func activationDone(w http.ResponseWriter, r *http.Request, err error, msg string) {
	switch {
	case errors.Is(err, repository.ErrNotProspect):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrProspectInvalid):
		http.Error(w, "Check the prices", http.StatusBadRequest)
	case errors.Is(err, repository.ErrNothingToPublish):
		http.Error(w, "Set a selling price for at least one item first", http.StatusConflict)
	case errors.Is(err, repository.ErrPickupAddressRequired):
		http.Error(w, "Add a pickup address to your store first", http.StatusConflict)
	case err != nil:
		log.Println("❌ review business:", err)
		http.Error(w, "Could not save", http.StatusServiceUnavailable)
	default:
		http.Redirect(w, r, "/review-business?msg="+msg, http.StatusSeeOther)
	}
}

var reviewTmpl = mustProspectTemplate(`<p class="note"><a href="/dashboard">Back to dashboard</a></p>
<h1>Review {{.Name}}</h1>{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
<p>Reference prices come from the source and are unconfirmed. They are never used as your selling price. Type the price you want to charge for each item.</p>
<form method="post" action="/review-business/prices">
{{range .Items}}<label>{{.Name}} <span class="note">({{.Category}}, reference {{.Ref}}{{if .Published}}, live{{end}})</span>
<input name="price-{{.ID}}" inputmode="decimal" maxlength="10" value="{{.Price}}" placeholder="Your price in dollars"></label>
{{else}}<p>No items.</p>{{end}}
<button>Save my prices</button></form>
<h2>Online ordering</h2>
{{if .Live}}<p>Online ordering is on.</p>{{else}}
<form method="post" action="/review-business/activate">
<p>This publishes only the items you gave a price and turns your online store on for customers.</p>
<label><input type="checkbox" name="confirm" value="yes" required style="width:auto;min-height:24px"> I confirm: turn on online ordering now</label>
<button>Turn on online ordering</button></form>{{end}}`)
