package handlers

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// Cart quantities persist in a tenant-path cookie; all values remain untrusted.
// No stock is reserved and no order is created here.
var cartPage = template.Must(template.New("cart").Funcs(template.FuncMap{"money": func(cents int64) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) }}).Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Shopping cart</title></head><body><main style="max-width:680px;margin:auto;padding:20px;font:16px system-ui"><h1>Your cart</h1><a href="/shop/{{.Slug}}">Back to shop</a><form method="post" action="/shop/{{.Slug}}/cart?replace=1">{{range .Lines}}<p>{{.Name}} — {{money .Price}} each <label>Quantity <input type="number" name="qty_{{.ID}}" min="0" max="100" value="{{.Quantity}}"></label> · {{money .Total}}</p>{{else}}<p>Your cart is empty.</p>{{end}}<button>Update cart</button></form><h2>Subtotal: {{money .Subtotal}}</h2><p>Taxes and fulfillment fees are not included. Availability is checked again at checkout. {{if .Lines}}<a href="/shop/{{.Slug}}/cart/checkout">Continue to pickup checkout</a>{{end}}</p></main></body></html>`))

type cartLine struct {
	ID       int
	Name     string
	Price    int64
	Quantity int
	Total    int64
}

func NewCartHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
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
		saved := readCartCookie(r, store.WorkspaceID)
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid cart", http.StatusBadRequest)
			return
		}
		if len(r.PostForm) > 100 {
			http.Error(w, "Too many cart items", http.StatusBadRequest)
			return
		}
		view := struct {
			Slug     string
			Lines    []cartLine
			Subtotal int64
		}{Slug: store.Slug}
		items, err := parseCartQuantities(r.PostForm)
		if err != nil {
			http.Error(w, "Invalid cart quantities", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			items = saved
		} else if r.URL.Query().Get("replace") != "1" {
			items, err = mergeCartQuantities(saved, items)
			if err != nil {
				http.Error(w, "Cart limit exceeded", http.StatusBadRequest)
				return
			}
		}
		for _, item := range items {
			id, qty := item.ID, item.Quantity
			line := cartLine{ID: id, Quantity: qty}
			var stock int
			err := db.QueryRow(r.Context(), `SELECT p.name,(p.online_price*100)::bigint,p.stock_quantity FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND (p.online_pickup OR p.online_delivery OR p.online_shipping)`, slug, store.WorkspaceID, id).Scan(&line.Name, &line.Price, &stock)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && stock < qty) {
				http.Error(w, "An item is unavailable in the requested quantity. Return to the shop and try again.", http.StatusConflict)
				return
			}
			if err != nil {
				http.Error(w, "Cart unavailable", http.StatusServiceUnavailable)
				return
			}
			line.Total = line.Price * int64(qty)
			view.Subtotal += line.Total
			view.Lines = append(view.Lines, line)
		}
		if r.Method == http.MethodPost {
			data, _ := json.Marshal(cartCookie{WorkspaceID: store.WorkspaceID, Items: items})
			http.SetCookie(w, &http.Cookie{Name: "aum_cart", Value: base64.RawURLEncoding.EncodeToString(data), Path: "/shop/" + store.Slug + "/cart", MaxAge: 86400, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = cartPage.Execute(w, view)
	})
}

type cartQuantity struct {
	ID       int
	Quantity int
}

func parseCartQuantities(form url.Values) ([]cartQuantity, error) {
	if len(form) > 100 {
		return nil, errors.New("too many fields")
	}
	var items []cartQuantity
	for key, values := range form {
		if len(key) < 5 || key[:4] != "qty_" || len(values) != 1 {
			return nil, errors.New("invalid cart item")
		}
		id, e1 := strconv.Atoi(key[4:])
		qty, e2 := strconv.Atoi(values[0])
		if e1 != nil || e2 != nil || id <= 0 || qty < 0 || qty > 100 || key != "qty_"+strconv.Itoa(id) {
			return nil, errors.New("invalid quantity")
		}
		if qty > 0 {
			items = append(items, cartQuantity{ID: id, Quantity: qty})
		}
	}
	if len(items) > 50 {
		return nil, errors.New("too many selected items")
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, nil
}

type cartCookie struct {
	WorkspaceID int
	Items       []cartQuantity
}

func readCartCookie(r *http.Request, workspaceID int) []cartQuantity {
	cookie, err := r.Cookie("aum_cart")
	if err != nil || len(cookie.Value) > 3800 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return nil
	}
	var saved cartCookie
	if json.Unmarshal(raw, &saved) != nil || saved.WorkspaceID != workspaceID || len(saved.Items) > 50 {
		return nil
	}
	form := make(url.Values)
	for _, item := range saved.Items {
		key := "qty_" + strconv.Itoa(item.ID)
		form.Add(key, strconv.Itoa(item.Quantity))
	}
	items, err := parseCartQuantities(form)
	if err != nil {
		return nil
	}
	return items
}

func mergeCartQuantities(saved, added []cartQuantity) ([]cartQuantity, error) {
	form := make(url.Values)
	for _, item := range saved {
		form.Set("qty_"+strconv.Itoa(item.ID), strconv.Itoa(item.Quantity))
	}
	for _, item := range added {
		key := "qty_" + strconv.Itoa(item.ID)
		old, _ := strconv.Atoi(form.Get(key))
		form.Set(key, strconv.Itoa(old+item.Quantity))
	}
	return parseCartQuantities(form)
}
