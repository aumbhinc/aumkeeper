package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// StockCountHandler serves shelf counts for owners and admins (#432):
//
//	GET  /products/counts        recent counts and the new count form
//	POST /products/counts        save a draft count, then review it
//	GET  /products/counts/{id}   review expected vs counted
//	POST /products/counts/{id}   action=post|discard
type StockCountHandler struct {
	Renderer *render.Renderer
	DB       repository.StockCountDB
	Location *time.Location
}

func NewStockCountHandler(r *render.Renderer, db repository.StockCountDB, loc *time.Location) *StockCountHandler {
	return &StockCountHandler{Renderer: r, DB: db, Location: loc}
}

var stockCountNotices = map[string]string{
	"posted":    "Count posted. Stock now matches your shelves, and each change is in the product's history.",
	"already":   "This count is already closed (posted or discarded), so nothing changed.",
	"discarded": "Count discarded. Stock was not changed.",
}

func (h *StockCountHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() {
		http.Error(w, "Only the workspace owner or an admin can count stock.", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	switch {
	case id == 0 && r.Method == http.MethodGet:
		h.list(w, r, http.StatusOK, "", nil)
	case id == 0 && r.Method == http.MethodPost:
		h.create(w, r, acct)
	case r.Method == http.MethodGet:
		h.review(w, r, id, http.StatusOK, "")
	case r.Method == http.MethodPost:
		h.act(w, r, acct, id)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func signed(n int) string {
	switch {
	case n > 0:
		return "+" + strconv.Itoa(n)
	case n < 0:
		return "−" + strconv.Itoa(-n)
	}
	return "0"
}

var countStatus = map[string]string{domain.CountDraft: "Draft", domain.CountPosted: "Posted", domain.CountDiscarded: "Discarded"}

func (h *StockCountHandler) render(w http.ResponseWriter, r *http.Request, status int, title string, v render.StockCountView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "stock_count", &render.RenderData{
		Account: accountFor(r), Title: title, Description: "Count your shelves and fix stock differences",
		Page: "products", StockCount: v,
	})
}

// list shows recent counts and the new count form. entered carries typed
// quantities back after an error.
func (h *StockCountHandler) list(w http.ResponseWriter, r *http.Request, status int, errMsg string, entered map[int]string) {
	loc := config.BusinessLocation(r.Context(), h.Location)
	v := render.StockCountView{Error: errMsg, Notice: stockCountNotices[r.URL.Query().Get("done")], Token: newFormToken()}
	// Read before the products: a change in between is then asked about,
	// never missed. A form shown again after an error keeps its first value.
	since, err := repository.LatestStockMovement(r.Context(), h.DB, workspaceID(r))
	v.Since = strconv.FormatInt(since, 10)
	if entered != nil {
		v.Since = r.PostFormValue("since")
	}
	var products []repository.CountableProduct
	if err == nil {
		products, err = h.countable(r, &v)
	}
	if err == nil {
		var recent []repository.StockCountSummary
		recent, err = repository.RecentStockCounts(r.Context(), h.DB, workspaceID(r), 20)
		for _, c := range recent {
			v.Recent = append(v.Recent, render.CountSummaryRow{ID: c.ID, Status: countStatus[c.Status],
				When: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"), By: c.By, Products: c.Products, Difference: signed(c.Difference)})
		}
	}
	if err != nil {
		log.Println("❌ Stock count list:", err)
		v.Error = "Stock counts are unavailable right now. Please try again."
		status = http.StatusInternalServerError
	}
	for _, p := range products {
		v.Products = append(v.Products, render.CountProductRow{ID: p.ID, Name: p.Name, SKU: p.SKU, Unit: p.Unit, Stock: p.Stock,
			Entered: entered[p.ID]})
	}
	h.render(w, r, status, "Count stock", v)
}

// A business with more than countAll products gets them countPage at a time,
// with a search: all of them on one page is too much for a phone, and for
// this machine (#1415).
const countAll, countPage = 2000, 100

// countable lists the products on the form: all, or the page that q and from
// in the address, or in the form sent, ask for.
func (h *StockCountHandler) countable(r *http.Request, v *render.StockCountView) ([]repository.CountableProduct, error) {
	n, err := repository.CountActiveProducts(r.Context(), h.DB, workspaceID(r))
	if err != nil || n == 0 {
		return nil, err
	}
	if n <= countAll {
		products, _, err := repository.CountableProducts(r.Context(), h.DB, workspaceID(r), "", 0, countAll)
		return products, err
	}
	v.Paged = true
	v.Query, _ = cutText(strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(r.FormValue("q"), ""), "\x00", "")), 100)
	v.From, _ = strconv.Atoi(r.FormValue("from"))
	v.From = min(max(v.From, 0), n)
	products, found, err := repository.CountableProducts(r.Context(), h.DB, workspaceID(r), v.Query, v.From, countPage)
	v.Found, v.First, v.Last = found, v.From+1, v.From+len(products)
	page := func(from int) string {
		return "/products/counts?" + url.Values{"q": {v.Query}, "from": {strconv.Itoa(from)}}.Encode()
	}
	if v.Last < found {
		v.Next = page(v.Last)
	}
	if v.From > 0 {
		v.Previous = page(max(v.From-countPage, 0))
	}
	return products, err
}

// cutText is the first n characters of s, and whether that is less.
func cutText(s string, n int) (string, bool) {
	if r := []rune(s); len(r) > n {
		return string(r[:n]), true
	}
	return s, false
}

func (h *StockCountHandler) create(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	counted := map[int]int{}
	entered := map[int]string{}
	for key, vals := range r.PostForm {
		if pid, ok := strings.CutPrefix(key, "count-"); ok && len(vals) > 0 {
			if n, err := strconv.Atoi(pid); err == nil {
				entered[n] = vals[0]
			}
		}
	}
	for key, vals := range r.PostForm {
		pid, ok := strings.CutPrefix(key, "count-")
		if !ok || len(vals) == 0 || strings.TrimSpace(vals[0]) == "" {
			continue // left blank: not counted
		}
		id, err1 := strconv.Atoi(pid)
		n, err2 := strconv.Atoi(strings.TrimSpace(vals[0]))
		if err1 != nil || err2 != nil || n < 0 || n > 10_000_000 {
			h.list(w, r, http.StatusBadRequest, "Enter whole numbers of 0 or more for the products you counted.", entered)
			return
		}
		counted[id] = n
	}
	if len(counted) == 0 {
		h.list(w, r, http.StatusBadRequest, "Enter the count for at least one product. Leave the rest blank.", entered)
		return
	}
	note := strings.TrimSpace(r.PostFormValue("note"))
	if len(note) > 300 {
		note = note[:300]
	}
	token := r.PostFormValue("token")
	if len(token) > 64 {
		token = ""
	}
	since, err := strconv.ParseInt(r.PostFormValue("since"), 10, 64)
	if err != nil {
		since = -1 // a form opened before it carried this
	}
	id, err := repository.CreateStockCount(r.Context(), h.DB, workspaceID(r), counted, note, token, since, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		h.list(w, r, http.StatusBadRequest, "One of those products is no longer in your catalog. Refresh and count again.", entered)
	case err != nil:
		log.Println("❌ Stock count create:", err)
		h.list(w, r, http.StatusInternalServerError, "The count could not be saved. Please try again.", entered)
	default:
		http.Redirect(w, r, fmt.Sprintf("/products/counts/%d", id), http.StatusSeeOther)
	}
}

func (h *StockCountHandler) review(w http.ResponseWriter, r *http.Request, id, status int, errMsg string) {
	loc := config.BusinessLocation(r.Context(), h.Location)
	c, err := repository.GetStockCount(r.Context(), h.DB, workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ Stock count review:", err)
		http.Error(w, "This count is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	cv := &render.CountReview{ID: c.ID, Status: countStatus[c.Status], Draft: c.Status == domain.CountDraft, Note: c.Note,
		CreatedBy: c.CreatedEmail, CreatedAt: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"), PostedBy: c.PostedEmail}
	if c.PostedAt != nil {
		cv.PostedAt = c.PostedAt.In(loc).Format("Mon, Jan 2, 3:04 PM")
	}
	for _, l := range c.Lines {
		row := render.CountLineRow{ProductID: l.ProductID, Name: l.Name, SKU: l.SKU, Unit: l.Unit, Expected: l.Expected,
			Counted: l.Counted, Difference: signed(l.Variance()), Negative: l.Variance() < 0, Positive: l.Variance() > 0,
			Current: l.Current, KeepResult: l.Current + l.Variance()}
		if cv.Draft {
			row.Stale = l.CountedSince
			row.Changed = l.Changed() && !l.CountedSince
			moves := "movements"
			if l.MovesSince == 1 {
				moves = "movement"
			}
			switch {
			case row.Stale:
				cv.Stale++
				row.ChangeNote = "Another count was posted for this product after you counted it. Count it again in a new count."
			case row.Changed:
				cv.NeedsChoice++
				row.ChangeNote = fmt.Sprintf("Stock changed by %s since you counted (%d %s), so it's %d now.",
					signed(l.MovedSince), l.MovesSince, moves, l.Current)
			}
		} else if l.AppliedChange != nil {
			row.Applied = signed(*l.AppliedChange)
		}
		cv.Lines = append(cv.Lines, row)
	}
	v := render.StockCountView{Count: cv, Error: errMsg, Notice: stockCountNotices[r.URL.Query().Get("done")]}
	h.render(w, r, status, fmt.Sprintf("Stock count #%d", c.ID), v)
}

func (h *StockCountHandler) act(w http.ResponseWriter, r *http.Request, acct domain.Account, id int) {
	back := fmt.Sprintf("/products/counts/%d", id)
	if r.PostFormValue("action") == "discard" {
		err := repository.DiscardStockCount(r.Context(), h.DB, workspaceID(r), id)
		switch {
		case errors.Is(err, repository.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, repository.ErrCountClosed):
			h.review(w, r, id, http.StatusConflict, "This count was already posted, so it can't be discarded.")
		case err != nil:
			log.Println("❌ Stock count discard:", err)
			h.review(w, r, id, http.StatusInternalServerError, "The count could not be discarded. Please try again.")
		default:
			http.Redirect(w, r, "/products/counts?done=discarded", http.StatusSeeOther)
		}
		return
	}
	decisions := map[int]string{}
	for key, vals := range r.PostForm {
		if pid, ok := strings.CutPrefix(key, "apply-"); ok && len(vals) > 0 {
			if n, err := strconv.Atoi(pid); err == nil {
				decisions[n] = vals[0]
			}
		}
	}
	err := repository.PostStockCount(r.Context(), h.DB, workspaceID(r), id, decisions, acct.User)
	var stale *repository.ErrCountStale
	var below *repository.ErrStockBelowZero
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrCountClosed):
		http.Redirect(w, r, back+"?done=already", http.StatusSeeOther)
	case errors.Is(err, repository.ErrCountNeedsDecision):
		h.review(w, r, id, http.StatusConflict, "Stock changed for some products after you counted them. Choose how to apply each one, then post again.")
	case errors.As(err, &stale):
		h.review(w, r, id, http.StatusConflict, stale.Product+" was counted again since. Remove it by starting a new count, or discard this one.")
	case errors.As(err, &below):
		h.review(w, r, id, http.StatusConflict, "Applying this count would make stock go below zero. Set it to exactly what you counted instead.")
	case err != nil:
		log.Println("❌ Stock count post:", err)
		h.review(w, r, id, http.StatusInternalServerError, "The count could not be posted. Please try again.")
	default:
		http.Redirect(w, r, back+"?done=posted", http.StatusSeeOther)
	}
}
