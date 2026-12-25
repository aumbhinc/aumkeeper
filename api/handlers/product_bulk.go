package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Changing many products at once (#1699), for owners and admins:
//
//	GET  /products/bulk/count    how many the list's ?q=&show=&category=&family= holds
//	GET  /products/bulk/suggest  suggested categories for products without one
//	POST /products/bulk/check    what a change would do; nothing changes
//	POST /products/bulk/apply    makes the change that was checked
//
// The products are either the ticked ids or everything the list's filters
// hold, resolved here by the list's own query. Nothing here can put a product
// online: that stays on the publishing pages, with their age checks.

func (h *ProductsHandler) bulk(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !canPrice(r) || workspaceID(r) <= 0 {
		http.Error(w, "Only an owner or admin can change many products at once.", http.StatusForbidden)
		return
	}
	get := r.Method == http.MethodGet
	post := r.Method == http.MethodPost
	switch {
	case r.URL.Path == "/products/bulk/count" && get:
		h.bulkCount(w, r)
	case r.URL.Path == "/products/bulk/suggest" && get:
		h.bulkSuggest(w, r)
	case (r.URL.Path == "/products/bulk/check" || r.URL.Path == "/products/bulk/apply") && post:
		if err := r.ParseForm(); err != nil {
			formProblem(w, r, http.StatusBadRequest, "That didn't go through", "Nothing was changed. Open Products and choose the products again.")
			return
		}
		h.bulkStep(w, r, r.URL.Path == "/products/bulk/apply")
	default:
		http.NotFound(w, r)
	}
}

// listShows are the tabs of the products list.
var listShows = []string{repository.ShowActive, repository.ShowInactive, repository.ShowRestock,
	repository.ShowUncounted, repository.ShowNoPhoto, repository.ShowNoPrice, repository.ShowBelowCost}

func listQuery(v url.Values) repository.ProductQuery {
	return repository.ProductQuery{Text: v.Get("q"), Category: v.Get("category"), Family: v.Get("family"), Show: v.Get("show")}
}

// bulkBack is the products list as the owner left it.
func bulkBack(v url.Values) url.Values {
	to := url.Values{}
	for _, k := range []string{"q", "show", "category", "family"} {
		if s := v.Get(k); s != "" && !(k == "show" && (s == repository.ShowActive || !slices.Contains(listShows, s))) {
			to.Set(k, s)
		}
	}
	return to
}

func bulkURL(path string, v url.Values) string {
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

func (h *ProductsHandler) bulkCount(w http.ResponseWriter, r *http.Request) {
	query := listQuery(r.URL.Query())
	if !slices.Contains(listShows, query.Show) {
		http.Error(w, "Unknown list.", http.StatusBadRequest)
		return
	}
	query.Limit = 1
	_, found, err := h.ProductService.SearchProducts(r.Context(), workspaceID(r), query)
	if err != nil {
		log.Println("❌ bulk count:", err)
		http.Error(w, "The products could not be counted.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"found":%d}`, found)
}

func (h *ProductsHandler) bulkPage(w http.ResponseWriter, r *http.Request, status int, v render.ProductBulkView) {
	data := &render.RenderData{Title: "Change products", Page: "products", Account: accountFor(r), ProductBulk: v}
	h.Renderer.RenderStatus(w, status, "product_bulk", data)
}

func (h *ProductsHandler) bulkFailed(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("❌ bulk products workspace=%d: %v", workspaceID(r), err)
	formProblem(w, r, http.StatusInternalServerError, "The products weren't changed", "Something went wrong and nothing was changed. Please try again in a minute.")
}

func (h *ProductsHandler) bulkStep(w http.ResponseWriter, r *http.Request, apply bool) {
	f, ctx, ws := r.PostForm, r.Context(), workspaceID(r)
	v := render.ProductBulkView{Step: "check", Action: f.Get("action"), Back: bulkURL("/products", bulkBack(f))}
	req := services.BulkRequest{Action: v.Action}
	switch v.Action {
	case services.BulkSuggest:
		v.Back = "/products/bulk/suggest"
		v.Groups, req.Groups = f["group"], f["group"]
		if len(req.Groups) == 0 {
			h.suggestPage(w, r, http.StatusOK, "Tick at least one group.")
			return
		}
	case services.BulkCategory, services.BulkOffline:
		if f.Get("all") == "1" {
			v.All, v.Q, v.Show, v.Category, v.Family = true, f.Get("q"), f.Get("show"), f.Get("category"), f.Get("family")
			if !slices.Contains(listShows, v.Show) {
				formProblem(w, r, http.StatusBadRequest, "That didn't go through", "Nothing was changed. Open Products and choose the products again.")
				return
			}
			req.Select = listQuery(f)
		} else {
			ids := []int{}
			for _, s := range strings.Split(f.Get("ids"), ",") {
				if id, err := strconv.Atoi(s); err == nil && id > 0 {
					ids = append(ids, id)
				}
			}
			v.IDs, v.Q, v.Show, v.Category, v.Family = f.Get("ids"), f.Get("q"), f.Get("show"), f.Get("category"), f.Get("family")
			req.Select = repository.ProductQuery{IDs: ids}
		}
	default:
		http.NotFound(w, r)
		return
	}
	if v.Action == services.BulkCategory {
		categories, err := h.ProductService.ProductCategories(ctx, ws, false)
		if err != nil {
			h.bulkFailed(w, r, err)
			return
		}
		v.Categories = categories
		name := f.Get("newname")
		if strings.TrimSpace(name) == "" {
			name = f.Get("to")
		}
		to, problem := services.CleanCategory(name)
		if strings.TrimSpace(name) == "" || problem != "" {
			// Ask which category, saying what was wrong with one that was given.
			v.Step, v.To = "choose", to
			if f.Has("newname") {
				v.Error = problem
			}
			plan, err := h.ProductService.PlanBulk(ctx, ws, services.BulkRequest{Action: services.BulkOffline, Select: req.Select})
			if err != nil {
				h.bulkFailed(w, r, err)
				return
			}
			v.Total = plan.Total
			h.bulkPage(w, r, http.StatusOK, v)
			return
		}
		// "drinks" means the Drinks the business already has.
		if !slices.Contains(categories, to) {
			if i := slices.IndexFunc(categories, func(c string) bool { return strings.EqualFold(c, to) }); i >= 0 {
				to = categories[i]
			}
		}
		v.To, req.Category = to, to
	}

	if apply && f.Get("confirm") == "yes" {
		n, err := h.ProductService.ApplyBulk(ctx, ws, req, f.Get("seen"), actor(r), canPrice(r))
		var released *repository.Released
		switch {
		case errors.As(err, &released):
			// The plan below says so, with nothing to confirm.
		case errors.Is(err, services.ErrBulkChanged) && req.Action == services.BulkSuggest:
			h.suggestPage(w, r, http.StatusOK, suggestionsChanged)
			return
		case errors.Is(err, services.ErrBulkChanged):
			v.Changed = true // and show the new numbers below
		case err != nil:
			h.bulkFailed(w, r, err)
			return
		default:
			to := bulkBack(f)
			msg := "categorized"
			switch {
			case n == 0:
				msg = "unchanged"
			case req.Action == services.BulkOffline:
				msg = "offline"
			}
			to.Set("msg", msg)
			to.Set("n", strconv.Itoa(n))
			log.Printf("✅ bulk products workspace=%d user=%d action=%s changed=%d", ws, actor(r).ID, req.Action, n)
			http.Redirect(w, r, bulkURL("/products", to), http.StatusSeeOther)
			return
		}
	}

	plan, err := h.ProductService.PlanBulk(ctx, ws, req)
	if errors.Is(err, services.ErrBulkChanged) {
		h.suggestPage(w, r, http.StatusOK, suggestionsChanged)
		return
	}
	if err != nil {
		h.bulkFailed(w, r, err)
		return
	}
	v.Total, v.Names, v.More, v.Change, v.Same, v.Seen = plan.Total, plan.Names, plan.Total-len(plan.Names), plan.Change, plan.Total-plan.Change, plan.Seen
	for _, m := range plan.Moves {
		v.Moves = append(v.Moves, render.ProductBulkMove(m))
	}
	if x := plan.Released; x != nil {
		v.ReleasedCount, v.ReleasedMore, v.ReleasedFrom = x.Count, x.Count-len(x.First), strings.Join(x.Categories, ", ")
		for _, p := range x.First {
			v.Released = append(v.Released, render.ProductRef(p))
		}
	}
	h.bulkPage(w, r, http.StatusOK, v)
}

// suggestionsChanged is true after a second tap too, when the first one did
// the work.
const suggestionsChanged = "The products changed since you checked them, so nothing more was changed. These are the suggestions now."

func (h *ProductsHandler) bulkSuggest(w http.ResponseWriter, r *http.Request) {
	h.suggestPage(w, r, http.StatusOK, "")
}

func (h *ProductsHandler) suggestPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	groups, state, err := h.ProductService.SuggestCategories(r.Context(), workspaceID(r))
	if err != nil {
		log.Printf("❌ suggest categories workspace=%d: %v", workspaceID(r), err)
		http.Error(w, "The suggestions could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	v := render.ProductBulkView{Step: "suggest", Action: services.BulkSuggest, Back: "/products", Error: problem, Filed: state.Filed, Unfiled: state.Unfiled}
	for _, g := range groups {
		v.Suggestions = append(v.Suggestions, render.ProductSuggestion{Key: g.Key, Category: g.Category, Reason: g.Reason, Count: len(g.IDs), Examples: g.Examples})
	}
	h.bulkPage(w, r, status, v)
}

// bulkNotice says on the list what a change did. Only the number comes from
// the address.
func bulkNotice(msg, count string) string {
	n, err := strconv.Atoi(count)
	if msg == "unchanged" {
		return "Nothing needed changing: those products are already as you asked."
	}
	if err != nil || n <= 0 {
		return ""
	}
	products, was := "products", "were"
	if n == 1 {
		products, was = "product", "was"
	}
	if msg == "offline" {
		return fmt.Sprintf("%d %s %s taken offline.", n, products, was)
	}
	return fmt.Sprintf("%d %s %s put in the category.", n, products, was)
}
