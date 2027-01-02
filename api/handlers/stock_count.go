package handlers

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// StockCountHandler serves shelf counts (#432). Members count; owners and
// admins also check and post (see stock_count_staff.go):
//
//	GET  /products/counts        recent counts and the new count form
//	POST /products/counts        save a draft count, then review it
//	GET  /products/counts/{id}   review expected vs counted
//	GET  /products/counts/rows   more of a large catalog's products (#1395)
//	POST /products/counts/{id}   action=post|discard|leave-out|undo|join|remove-area|
//	                            recheck|leave-unsure
//	GET  /products/counts/{id}/{list}  changes.csv or left-out.csv
//	GET  /products/counts/file   count from a file (#1747)
//	POST /products/counts/file   read it into a draft count
//	GET  /products/counts/sheet.csv    a sheet to count on
//	POST /products/counts/learn  what an unknown barcode is (#458)
type StockCountHandler struct {
	Renderer *render.Renderer
	DB       repository.StockCountDB
	Location *time.Location
	Products *services.ProductService // saves barcodes learned while counting
}

func NewStockCountHandler(r *render.Renderer, db repository.StockCountDB, loc *time.Location) *StockCountHandler {
	return &StockCountHandler{Renderer: r, DB: db, Location: loc}
}

var stockCountNotices = map[string]string{
	"posted":      "Count posted. Stock now matches your shelves, and each change is in the product's history.",
	"already":     "This count is already closed (posted or discarded), so nothing changed.",
	"discarded":   "Count discarded. Stock was not changed.",
	"adjusted":    "Changes posted. Each one is in the product's history.",
	"undone":      "Undone. Stock was put back with new entries in each product's history, and the original count is kept.",
	"left-out":    "Products counted again since were left out. The rest can be posted.",
	"left-unsure": "The numbers nobody was sure of were left out. Those products keep the stock they had.",
	"added":       "Added. Each product's areas are added together below.",
	"removed":     "Area removed. Its numbers are no longer in this count.",
	"rechecked":   "New number saved.",
}

func (h *StockCountHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !mayCount(acct) {
		http.Error(w, "You can't count stock here.", http.StatusForbidden)
		return
	}
	manager := acct.CanManageTeam()
	if !manager && (r.URL.Path == countFilePath || r.URL.Path == countSheetPath || r.PathValue("list") != "") {
		http.Error(w, "Only the workspace owner or an admin can do this.", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == countFilePath:
		h.file(w, r, acct)
		return
	case r.URL.Path == countSheetPath:
		h.sheet(w, r)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // a changed product of 10,000 takes some 20 bytes
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	if r.PathValue("id") == countRowsID && r.Method == http.MethodGet {
		h.rows(w, r)
		return
	}
	if r.URL.Path == countLearnPath {
		h.learn(w, r, acct)
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	switch {
	case id == 0 && r.Method == http.MethodGet:
		h.list(w, r, http.StatusOK, "", nil)
	case id == 0 && r.Method == http.MethodPost:
		h.create(w, r, acct)
	case r.Method == http.MethodGet && r.PathValue("list") != "":
		h.download(w, r, id, r.PathValue("list"))
	case r.Method == http.MethodGet:
		h.review(w, r, id, http.StatusOK, "")
	case r.Method == http.MethodPost:
		if manager || h.staffMay(w, r, acct, id) {
			h.act(w, r, acct, id)
		}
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

// countWhat names a recent entry that isn't a shelf count.
var countWhat = map[string]string{domain.CountAdjustment: "Changes", domain.CountUndo: "Undo"}

var countStatus = map[string]string{domain.CountDraft: "Draft", domain.CountPosted: "Posted", domain.CountDiscarded: "Discarded"}

func (h *StockCountHandler) render(w http.ResponseWriter, r *http.Request, status int, title string, v render.StockCountView) {
	w.Header().Set("Cache-Control", "private, no-store")
	v.Business = workspaceID(r)
	// Without these the device only keeps its typed numbers longer.
	closed, err := repository.ClosedCountTokens(r.Context(), h.DB, v.Business, 50)
	if err != nil {
		log.Println("❌ Stock count tokens:", err)
	}
	v.Closed = closed
	acct, _ := AccountFrom(r.Context())
	v.Blind = !acct.CanManageTeam()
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
	v.Into, _ = strconv.Atoi(r.URL.Query().Get("into"))
	if entered != nil {
		v.Area = repository.CleanArea(r.PostFormValue("area"))
		v.Into, _ = strconv.Atoi(r.PostFormValue("into"))
	}
	// Read before the products: a change in between is then asked about,
	// never missed. A form shown again after an error keeps its first value.
	since, err := repository.LatestStockMovement(r.Context(), h.DB, workspaceID(r))
	v.Since = strconv.FormatInt(since, 10)
	if entered != nil {
		v.Since = r.PostFormValue("since")
	}
	var products []repository.CountableProduct
	if err == nil {
		products, err = h.countable(r, &v, entered)
	}
	blind := !canPrice(r)
	if err == nil && blind {
		v.Recent, err = h.staffRecent(r, actor(r).Email)
	} else if err == nil {
		var recent []repository.StockCountSummary
		recent, err = repository.RecentStockCounts(r.Context(), h.DB, workspaceID(r), 20)
		for _, c := range recent {
			v.Recent = append(v.Recent, render.CountSummaryRow{ID: c.ID, Status: countStatus[c.Status],
				When: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"), By: c.By, Products: c.Products, Difference: signed(c.Difference), What: countWhat[c.Kind], JoinedInto: c.JoinedInto})
		}
	}
	if err == nil {
		v.Open, err = h.openCounts(r, loc)
	}
	var packs map[int][]domain.CountPack
	if err == nil {
		packs, err = repository.PacksToCount(r.Context(), h.DB, workspaceID(r), products)
	}
	if err != nil {
		log.Println("❌ Stock count list:", err)
		v.Error = "Stock counts are unavailable right now. Please try again."
		status = http.StatusInternalServerError
	}
	held, heldErr := repository.HeldForOpenOrders(r.Context(), h.DB, workspaceID(r))
	if heldErr != nil {
		log.Println("❌ Stock count list:", heldErr)
		v.Error = "Stock counts are unavailable right now. Please try again."
		status, products = http.StatusInternalServerError, nil
	}
	for _, p := range products {
		row := render.CountProductRow{ID: p.ID, Name: p.Name, SKU: p.SKU, Unit: p.Unit, Stock: p.Stock, Packs: packs[p.ID], Draft: p.Draft, Blind: blind,
			Entered: entered[p.ID], Held: held[p.ID], Seen: strconv.FormatInt(p.LastMove, 10)}
		if row.Entered != "" { // counted against what the form showed before
			row.Seen = r.PostFormValue(fmt.Sprintf("seen-%d", p.ID))
			row.Unsure = r.PostFormValue(fmt.Sprintf("unsure-%d", p.ID)) != ""
		}
		v.Products = append(v.Products, row)
	}
	h.render(w, r, status, "Count stock", v)
}

func (h *StockCountHandler) create(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	counted, seen := map[int]int{}, repository.SeenMoves{}
	var unsure []int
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
		if r.PostFormValue("unsure-"+pid) != "" {
			unsure = append(unsure, id)
		}
		if last, err := strconv.ParseInt(r.PostFormValue("seen-"+pid), 10, 64); err == nil && last >= 0 {
			seen[id] = last
		}
	}
	if len(counted) == 0 {
		h.list(w, r, http.StatusBadRequest, "Enter the count for at least one product. Leave the rest blank.", entered)
		return
	}
	area := repository.CleanArea(r.PostFormValue("area"))
	into, _ := strconv.Atoi(r.PostFormValue("into"))
	if into > 0 && area == "" {
		h.list(w, r, http.StatusBadRequest, fmt.Sprintf("Name the area you counted, for example Stock room, to add it to count #%d.", into), entered)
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
	id, err := repository.SaveStockCount(r.Context(), h.DB, workspaceID(r),
		repository.StockCountDraft{Kind: domain.CountShelf, Numbers: counted, Note: note, Token: token, Since: since, Seen: seen, Area: area, Unsure: unsure}, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		h.list(w, r, http.StatusBadRequest, "One of those products is no longer in your catalog. Refresh and count again.", entered)
	case err != nil:
		log.Println("❌ Stock count create:", err)
		h.list(w, r, http.StatusInternalServerError, "The count could not be saved. Please try again.", entered)
	case into > 0 && id != into:
		// Saved first: when it can't be added, its numbers are still there.
		h.join(w, r, id, into, area, false)
	default:
		http.Redirect(w, r, fmt.Sprintf("/products/counts/%d", id), http.StatusSeeOther)
	}
}

func (h *StockCountHandler) review(w http.ResponseWriter, r *http.Request, id, status int, errMsg string) {
	h.reviewAdding(w, r, id, status, errMsg, 0)
}

// reviewAdding is review after an area could not be added to another count.
// replaceInto is that count when it already has numbers for the area, so the
// owner can choose to replace them.
func (h *StockCountHandler) reviewAdding(w http.ResponseWriter, r *http.Request, id, status int, errMsg string, replaceInto int) {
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
	if err := h.areas(r, cv, c, loc); err != nil {
		log.Println("❌ Stock count areas:", err)
		http.Error(w, "This count is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	cv.ReplaceInto = replaceInto
	if acct, _ := AccountFrom(r.Context()); !acct.CanManageTeam() {
		if !workedOn(c, acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		h.staffReview(w, r, c, cv, status, errMsg, acct.User.Email)
		return
	}
	if cv.Draft {
		cv.Recheck = recheckRows(c, "")
	}
	var held map[int]int
	if cv.Draft {
		if held, err = repository.HeldWhenCounted(r.Context(), h.DB, workspaceID(r), c.ID); err != nil {
			log.Println("❌ Stock count review:", err)
			http.Error(w, "This count is unavailable right now. Please try again.", http.StatusInternalServerError)
			return
		}
	}
	seen := repository.SeenMoves{}
	for _, l := range c.Lines {
		row := render.CountLineRow{ProductID: l.ProductID, Name: l.Name, SKU: l.SKU, Unit: l.Unit, Expected: l.Expected,
			Counted: l.Counted, Difference: signed(l.Variance()), Negative: l.Variance() < 0, Positive: l.Variance() > 0,
			Current: l.Current, KeepResult: l.Current + l.Variance(), Held: held[l.ProductID], Areas: l.Areas, Draft: l.Draft}
		if l.Draft {
			cv.Drafts++
		}
		if l.Unsure && cv.Draft {
			row.Unsure = true
			cv.Unsure++
		}
		if row.Missing = missingAreas(c, l); row.Missing != "" {
			cv.PartAreas++
		}
		if cv.Draft && c.Kind == domain.CountAdjustment {
			if l.Changed() {
				row.ChangeNote = "Stock changed after the file was read. The change is added to the stock there is now."
			}
		} else if cv.Draft {
			row.Stale = l.CountedSince
			row.Changed = l.Changed() && !l.CountedSince && c.Kind == domain.CountShelf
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
				seen[l.ProductID] = l.LastMove
				row.ChangeNote = fmt.Sprintf("Stock changed by %s since you counted (%d %s), so it's %d now.",
					signed(l.MovedSince), l.MovesSince, moves, l.Current)
				row.Between = l.MovedBetweenAreas()
				if l.NearMoves > 0 {
					cv.NearChoice++
					row.Near, row.AfterResult = true, row.KeepResult-l.NearMoved
					row.ChangeNote = fmt.Sprintf("Stock changed by %s just before the time you gave, so it may be in your count or not.", signed(l.NearMoved))
					if l.MovesSince > l.NearMoves {
						row.ChangeNote += fmt.Sprintf(" It changed by %s after that, which is kept.", signed(l.MovedSince-l.NearMoved))
					}
				}
			}
		} else if l.AppliedChange != nil {
			row.Applied = signed(*l.AppliedChange)
		}
		cv.Lines = append(cv.Lines, row)
	}
	cv.Seen = seen.String()
	if err := h.summarize(r, cv, c); err != nil {
		log.Println("❌ Stock count undo plan:", err)
		http.Error(w, "This count is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	title := fmt.Sprintf("Stock count #%d", c.ID)
	if cv.Adjust {
		title = fmt.Sprintf("Stock changes #%d", c.ID)
	}
	v := render.StockCountView{Count: cv, Error: errMsg, Notice: stockCountNotices[r.URL.Query().Get("done")]}
	h.render(w, r, status, title, v)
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
	switch r.PostFormValue("action") {
	case "leave-out":
		_, err := repository.LeaveOutRecounted(r.Context(), h.DB, workspaceID(r), id)
		h.acted(w, r, id, err, back+"?done=left-out")
		return
	case "join":
		into, _ := strconv.Atoi(r.PostFormValue("into"))
		h.join(w, r, id, into, r.PostFormValue("area"), r.PostFormValue("replace") == "1")
		return
	case "recheck":
		h.recheck(w, r, id)
		return
	case "leave-unsure":
		h.acted(w, r, id, repository.LeaveOutUnsure(r.Context(), h.DB, workspaceID(r), id), back+"?done=left-unsure")
		return
	case "remove-area":
		area, _ := strconv.ParseInt(r.PostFormValue("remove"), 10, 64)
		err := repository.RemoveCountArea(r.Context(), h.DB, workspaceID(r), id, area)
		if errors.Is(err, repository.ErrLastArea) {
			h.review(w, r, id, http.StatusConflict, "This is the count's only area. Discard the count instead.")
			return
		}
		h.acted(w, r, id, err, back+"?done=removed")
		return
	case "undo":
		allowLongAnswer(w)
		undo, err := repository.UndoStockCount(r.Context(), h.DB, workspaceID(r), id, r.PostFormValue("plan"), acct.User)
		h.acted(w, r, id, err, fmt.Sprintf("/products/counts/%d?done=undone", undo))
		return
	}
	allowLongAnswer(w)
	decisions := map[int]string{}
	var seen repository.SeenMoves // none on a page from before it carried this
	if v, ok := r.PostForm["seen"]; ok {
		seen = repository.ParseSeenMoves(v[0])
	}
	for key, vals := range r.PostForm {
		if pid, ok := strings.CutPrefix(key, "apply-"); ok && len(vals) > 0 {
			if n, err := strconv.Atoi(pid); err == nil && n > 0 {
				decisions[n] = vals[0]
			}
		}
	}
	err := repository.PostStockCountSeen(r.Context(), h.DB, workspaceID(r), id,
		repository.CountDecisions{Each: decisions, All: r.PostFormValue("apply-all"), Near: r.PostFormValue("apply-near"), Seen: seen}, acct.User)
	var stale *repository.ErrCountStale
	var below *repository.ErrStockBelowZero
	var unknown *repository.ErrCountUnknown
	var unsure *repository.ErrCountUnsure
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrCountClosed):
		http.Redirect(w, r, back+"?done=already", http.StatusSeeOther)
	case errors.Is(err, repository.ErrCountNeedsDecision):
		h.review(w, r, id, http.StatusConflict, "Stock changed for some products after you counted them. Choose how to apply each one, then post again.")
	case errors.As(err, &unsure):
		h.review(w, r, id, http.StatusConflict, fmt.Sprintf("%s must be counted again first. Nothing was changed.", unsure.Product))
	case errors.As(err, &stale):
		h.review(w, r, id, http.StatusConflict, stale.Product+" was counted again since. Leave out the products counted again, then post the rest.")
	case errors.As(err, &unknown):
		h.review(w, r, id, http.StatusConflict, "Nobody has counted "+unknown.Product+", so there is nothing to add to. Nothing was changed. Discard this, count that product, and send the file again.")
	case errors.As(err, &below):
		h.review(w, r, id, http.StatusConflict, fmt.Sprintf("%s has only %d in stock, so this would make it go below zero. Nothing was changed. For a count, set it to exactly what you counted instead.", cmp.Or(below.Product, "A product"), below.Available))
	case err != nil:
		log.Println("❌ Stock count post:", err)
		h.review(w, r, id, http.StatusInternalServerError, "The count could not be posted. Please try again.")
	default:
		done := "posted"
		if r.PostFormValue("kind") == domain.CountAdjustment {
			done = "adjusted"
		}
		http.Redirect(w, r, back+"?done="+done, http.StatusSeeOther)
	}
}
