package handlers

import (
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// countRowsID, in place of a count's number, sends more rows of the count form of a large catalog
// (#1395): GET /products/counts/rows?q=&offset= or ?ids=1,2,3.
const countRowsID = "rows"

// maxCountIDs is how many products one request for rows by ID may name: the
// numbers typed on a device and kept for a later visit.
const maxCountIDs = 500

// countable is the products the new count form shows. A catalog of up to
// services.SmallCatalog active products is shown whole, as it always was. A
// larger one shows a page, found with ?q= and paged with ?offset=, and the
// rest are found or scanned (#1395): with 10,000 products the whole form
// was 3.6 MB. Products with a number typed before an error come back too.
func (h *StockCountHandler) countable(r *http.Request, v *render.StockCountView, entered map[int]string) ([]repository.CountableProduct, error) {
	ctx, ws := r.Context(), workspaceID(r)
	total, err := repository.CountableActive(ctx, h.DB, ws)
	if err != nil {
		return nil, err
	}
	if total <= services.SmallCatalog {
		return repository.CountableProducts(ctx, h.DB, ws)
	}
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get("q"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	offset = max(offset, 0)
	page, found, err := repository.CountableProductsPage(ctx, h.DB, ws, repository.CountQuery{Text: text, Limit: services.ProductPage, Offset: offset})
	if err != nil {
		return nil, err
	}
	v.Paged = &render.CountPage{Total: total, Found: found, Shown: len(page), Query: text, Next: nextOffset(offset, len(page), found)}
	var ids []int
	for id, n := range entered {
		if strings.TrimSpace(n) != "" && !slices.ContainsFunc(page, func(p repository.CountableProduct) bool { return p.ID == id }) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return page, nil
	}
	typed, _, err := repository.CountableProductsPage(ctx, h.DB, ws, repository.CountQuery{IDs: ids, Limit: len(ids)})
	return append(typed, page...), err
}

// rows answers the count page's script with more rows, as HTML from the
// same template as the page: the next page of a search, or the products a
// scan or this device's kept numbers name. Only this business's active
// products are ever sent.
func (h *StockCountHandler) rows(w http.ResponseWriter, r *http.Request) {
	ctx, ws := r.Context(), workspaceID(r)
	q := r.URL.Query()
	query := repository.CountQuery{Text: strings.TrimSpace(q.Get("q")), Limit: services.ProductPage}
	if s := q.Get("ids"); s != "" {
		query.IDs, query.Text = []int{}, ""
		for _, f := range strings.Split(s, ",")[:min(strings.Count(s, ",")+1, maxCountIDs)] {
			if id, err := strconv.Atoi(strings.TrimSpace(f)); err == nil && id > 0 {
				query.IDs = append(query.IDs, id)
			}
		}
		query.Limit = len(query.IDs)
	} else if offset, err := strconv.Atoi(q.Get("offset")); err == nil && offset > 0 {
		query.Offset = offset
	}
	var products []repository.CountableProduct
	found := 0
	var err error
	if query.IDs == nil || len(query.IDs) > 0 {
		products, found, err = repository.CountableProductsPage(ctx, h.DB, ws, query)
	}
	var held map[int]int
	if err == nil {
		held, err = repository.HeldForOpenOrders(ctx, h.DB, ws)
	}
	var packs map[int][]domain.CountPack
	if err == nil {
		packs, err = repository.PacksToCount(ctx, h.DB, ws, products)
	}
	if err != nil {
		log.Println("❌ Stock count rows:", err)
		http.Error(w, "The products could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	v := render.StockCountView{Paged: &render.CountPage{Found: found, Query: query.Text, Next: nextOffset(query.Offset, len(products), found)}}
	if query.IDs != nil {
		v.Paged.Next = 0
	}
	for _, p := range products {
		v.Products = append(v.Products, render.CountProductRow{ID: p.ID, Name: p.Name, SKU: p.SKU, Unit: p.Unit, Stock: p.Stock, Held: held[p.ID], Packs: packs[p.ID], Draft: p.Draft, Blind: !canPrice(r),
			Seen: strconv.FormatInt(p.LastMove, 10)})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "stock_count_rows", &render.RenderData{Account: accountFor(r), StockCount: v})
}
