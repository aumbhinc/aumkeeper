package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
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
		// Also accepts browsers that send only Origin (Safari before 16.4, #1357).
		if r.Method == http.MethodPost && !httpsec.IsSameOrigin(r) {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/review-business":
			renderReview(w, r, pool, http.StatusOK, reviewAnswer{Msg: reviewMessages[r.URL.Query().Get("msg")], LeftOut: r.URL.Query().Get("left") == "1"})
		case r.Method == http.MethodPost && r.URL.Path == "/review-business/prices":
			r.Body = http.MaxBytesReader(w, r.Body, 65536)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			prices, typed, bad := map[int]int64{}, map[int]string{}, map[int]bool{}
			why := "Fix the marked ones, then tap Save my prices." // or the currency's own reason
			for k, v := range r.PostForm {
				id, found := strings.CutPrefix(k, "price-")
				n, err := strconv.Atoi(id)
				if !found || err != nil || len(v) == 0 {
					continue
				}
				typed[n] = v[0]
				if strings.TrimSpace(v[0]) == "" {
					continue
				}
				plain, err := typedMoney(r, v[0])
				if err != nil {
					bad[n], why = true, err.Error()
					continue
				}
				c, ok := parseReferencePrice(plain)
				if !ok || c == nil || *c <= 0 || *c > repository.MaxOwnerPriceCents {
					bad[n] = true
					continue
				}
				prices[n] = *c
			}
			if len(bad) > 0 {
				renderReview(w, r, pool, http.StatusBadRequest, reviewAnswer{Typed: typed, Bad: bad,
					Problem: "Your prices aren't saved yet. " + why})
				return
			}
			_, err := repository.SetOwnerPrices(r.Context(), pool, acct.User.ID, acct.User.Email, ws, prices)
			activationDone(w, r, pool, err, "prices-saved")
		case r.Method == http.MethodPost && r.URL.Path == "/review-business/activate":
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil || r.PostForm.Get("confirm") != "yes" {
				renderReview(w, r, pool, http.StatusBadRequest, reviewAnswer{Problem: "Online ordering is still off. Tick the box to confirm, then tap Turn on online ordering."})
				return
			}
			done, err := repository.ActivateStore(r.Context(), pool, acct.User.ID, acct.User.Email, ws)
			activationDone(w, r, pool, err, "online-ordering-on"+leftOutQuery(done.LeftOut))
		default:
			http.NotFound(w, r)
		}
	})
}

// reviewMessages are the page's own success messages, by ?msg= code. Any
// other code shows nothing.
var reviewMessages = map[string]string{
	"prices-saved":       "Your prices are saved.",
	"online-ordering-on": "Customers can now order from your store online.",
}

// reviewAnswer is what the review page says besides the items. After a
// refused save, Typed holds every price as the owner typed it and Bad the
// items to fix (#1363).
type reviewAnswer struct {
	Msg, Problem string
	NeedAddress  bool // link to the store's pickup address
	LeftOut      bool // name the products left out for an age check
	Typed        map[int]string
	Bad          map[int]bool
}

func renderReview(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, status int, a reviewAnswer) {
	acct, _ := AccountFrom(r.Context())
	items, live, err := repository.ReviewItems(r.Context(), pool, acct.Workspace.ID)
	if errors.Is(err, repository.ErrNotProspect) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ review business:", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	rows := make([]map[string]any, len(items))
	focused := false
	for i, it := range items {
		row := map[string]any{"ID": it.ProductID, "Name": it.Name, "Category": it.Category, "Published": it.Published, "Price": "", "Ref": "none"}
		if it.RefCents != nil {
			row["Ref"] = businessCurrency(r).Plain(*it.RefCents)
		}
		if it.PriceCents > 0 {
			row["Price"] = fmt.Sprintf("%d.%02d", it.PriceCents/100, it.PriceCents%100)
		}
		if typed, ok := a.Typed[it.ProductID]; ok {
			row["Price"] = typed
		}
		if a.Bad[it.ProductID] {
			row["Bad"], row["Focus"] = true, !focused
			focused = true
		}
		rows[i] = row
	}
	var leftOut *leftOutView
	if a.LeftOut {
		leftOut = loadLeftOut(r, pool, acct.Workspace.ID, false)
	}
	unit := "dollars"
	if cur := businessCurrency(r); cur.Code != currency.DefaultCode {
		unit = cur.Code
	}
	prospectPageStatus(w, status, reviewTmpl, map[string]any{"LeftOut": leftOut, "Items": rows, "Unit": unit, "Live": live, "Name": acct.Workspace.Name,
		"Msg": a.Msg, "Problem": a.Problem, "NeedAddress": a.NeedAddress})
}

func activationDone(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, err error, msg string) {
	switch {
	case errors.Is(err, repository.ErrNotProspect):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrProspectInvalid):
		renderReview(w, r, pool, http.StatusBadRequest, reviewAnswer{Problem: "Your prices weren't saved. Check them and try again."})
	case errors.Is(err, repository.ErrNothingToPublish):
		renderReview(w, r, pool, http.StatusConflict, reviewAnswer{Problem: "Online ordering is still off. Type a price for at least one item and tap Save my prices first."})
	case errors.Is(err, repository.ErrOnlyAgeChecks):
		renderReview(w, r, pool, http.StatusConflict, reviewAnswer{LeftOut: true, Problem: "Online ordering is still off. Every item with a price needs a quick check first."})
	case errors.Is(err, repository.ErrPickupAddressRequired):
		renderReview(w, r, pool, http.StatusConflict, reviewAnswer{NeedAddress: true, Problem: "Online ordering is still off. Customers need a pickup address first."})
	case err != nil:
		log.Println("❌ review business:", err)
		formProblem(w, r, http.StatusServiceUnavailable, "That wasn't saved", "Something went wrong on our side. Please try again in a moment.")
	default:
		http.Redirect(w, r, "/review-business?msg="+msg, http.StatusSeeOther)
	}
}

var reviewTmpl = mustProspectTemplate(leftOutNotice + `<p class="note"><a href="/dashboard">Back to dashboard</a></p>
<h1>Review {{.Name}}</h1>{{if .Msg}}<p role="status">{{.Msg}}</p>{{end}}
{{if .Problem}}<p role="alert"><strong>{{.Problem}}</strong>{{if .NeedAddress}} <a href="/online-store#store-details">Add your pickup address</a>{{end}}</p>{{end}}
{{with .LeftOut}}{{template "left_out" .}}{{end}}
<p>Reference prices come from the source and are unconfirmed. They are never used as your selling price. Type the price you want to charge for each item.</p>
<form method="post" action="/review-business/prices">
{{range .Items}}<label>{{.Name}} <span class="note">({{.Category}}, reference {{.Ref}}{{if .Published}}, live{{end}})</span>
<input name="price-{{.ID}}" inputmode="decimal" maxlength="10" value="{{.Price}}" placeholder="Your price in {{$.Unit}}"{{if .Bad}} aria-invalid="true" aria-describedby="price-{{.ID}}-error" style="border:3px solid"{{if .Focus}} autofocus{{end}}{{end}}></label>
{{if .Bad}}<p id="price-{{.ID}}-error" style="margin:.25rem 0 0"><strong>Use a number above zero, such as 12.50.</strong></p>{{end}}
{{else}}<p>No items.</p>{{end}}
<button>Save my prices</button></form>
<h2>Online ordering</h2>
{{if .Live}}<p>Online ordering is on.</p>{{else}}
<form method="post" action="/review-business/activate">
<p>This publishes the items you gave a price and turns your online store on for customers.</p>
<label><input type="checkbox" name="confirm" value="yes" required style="width:auto;min-height:24px"> I confirm: turn on online ordering now</label>
<button>Turn on online ordering</button></form>{{end}}`)
