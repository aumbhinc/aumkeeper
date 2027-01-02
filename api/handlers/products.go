package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ProductsHandler serves the catalog (/products) and product pictures:
// GET /products/{id}/image shows one, POST /products/{id}/image uploads or
// replaces it, and POST /products/{id}/image/delete removes it.
// GET /products/rows is a page of a large catalog, /products/photos adds
// many pictures at once (product_photos.go), and /products/photograph takes
// them one product after another (product_photograph.go).
type ProductsHandler struct {
	Locations      *pgxpool.Pool
	Renderer       *render.Renderer
	ProductService *services.ProductService // nil when no database is configured
	// Online is the online store's database; nil hides it on product pages.
	Online repository.CommerceDB
	// Ingredients keeps what made-to-order dishes use; nil hides it (#1529).
	Ingredients *services.IngredientService
	// TaxCategories lists the business's tax categories; nil offers none.
	TaxCategories TaxCategoryLister
}

func NewProductsHandler(r *render.Renderer, svc *services.ProductService) *ProductsHandler {
	return &ProductsHandler{Renderer: r, ProductService: svc}
}

func (h *ProductsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/products" {
		if r.Method != http.MethodGet {
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		h.list(w, r)
		return
	}

	if h.ProductService == nil {
		http.Error(w, "Products are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/products/lookup" && r.Method == http.MethodGet {
		h.lookup(w, r)
		return
	}
	if r.URL.Path == "/products/rows" && r.Method == http.MethodGet {
		h.rows(w, r)
		return
	}
	if r.URL.Path == "/products/photograph" && r.Method == http.MethodGet {
		h.photograph(w, r)
		return
	}
	if r.URL.Path == "/products/photos" || strings.HasPrefix(r.URL.Path, "/products/photos/") {
		h.photos(w, r)
		return
	}

	// /products/{id}[/…]
	rest := strings.TrimPrefix(r.URL.Path, "/products/")
	idPart, action, _ := strings.Cut(rest, "/")
	id, err := strconv.Atoi(idPart)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if action != "image" && action != "image/delete" {
		if !h.productRoute(w, r, id, strings.TrimSuffix(action, "/")) {
			http.NotFound(w, r)
		}
		return
	}
	switch {
	case action == "image" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.serveImage(w, r, id)
	case action == "image" && r.Method == http.MethodPost:
		h.uploadImage(w, r, id)
	case action == "image/delete" && r.Method == http.MethodPost:
		h.removeImage(w, r, id)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *ProductsHandler) list(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{
		Title:       "Products",
		Description: "Product catalog, pricing and stock",
		Page:        "products",
	}

	if h.ProductService == nil {
		data.ProductsUnavailable = true
	} else if err := h.loadCatalog(r, data); err != nil {
		log.Println("❌ ListProducts error:", err)
		data.ProductsUnavailable = true
	} else {
		h.addAges(r, data.Products)
	}
	data.ProductsCanSeeCost = canPrice(r)
	if h.Online != nil && data.ProductsCanSeeCost {
		// The page is as good without it.
		n, err := repository.StaffCountsToCheck(r.Context(), h.Online, workspaceID(r))
		if err != nil {
			log.Println("❌ ListProducts counts:", err)
		}
		data.CountsToCheck = n
	}

	q := r.URL.Query()
	switch q.Get("msg") {
	case "added":
		data.ProductsNotice = "The product was added."
	case "image":
		data.ProductsNotice = "The picture was saved."
	case "image-removed":
		data.ProductsNotice = "The picture was removed."
	}
	if e := q.Get("error"); e != "" {
		// Only messages this handler wrote itself are shown.
		switch e {
		case "image-missing":
			data.ProductsError = "Choose a picture to upload."
		case "image-large":
			data.ProductsError = "Pictures can be up to 5 MB. Choose a smaller one."
		case "image-type":
			data.ProductsError = "Choose a JPEG, PNG, GIF or WebP picture, up to 8000 × 8000 pixels."
		}
	}

	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.OK(w, "products", data)
}

// loadCatalog fills in the catalog and its totals: every product of a small
// catalog, or the first page of a large one (#1391).
func (h *ProductsHandler) loadCatalog(r *http.Request, data *render.RenderData) error {
	ctx, ws := r.Context(), workspaceID(r)
	totals, err := h.ProductService.ProductTotals(ctx, ws)
	if err != nil {
		return err
	}
	if totals.Total <= services.SmallCatalog {
		products, err := h.ProductService.ListProducts(ctx, ws)
		if err != nil {
			return err
		}
		data.Products, data.ProductsSummary = productRows(r, products)
		return nil
	}
	categories, err := h.ProductService.ProductCategories(ctx, ws, false)
	if err != nil {
		return err
	}
	products, found, err := h.ProductService.SearchProducts(ctx, ws, repository.ProductQuery{Show: repository.ShowActive})
	if err != nil {
		return err
	}
	data.Products, _ = productRows(r, products)
	data.ProductsPaged = true
	data.ProductsFound, data.ProductsNext = found, nextOffset(0, len(products), found)
	data.ProductsSummary = render.ProductsSummary{
		Total: totals.Total, Active: totals.Active, Inactive: totals.Total - totals.Active,
		LowStock: totals.Restock, OutOfStock: totals.OutOfStock, NoReorderLevel: totals.NoReorderLevel, Uncounted: totals.Uncounted,
		NoPhoto: totals.NoPhoto, NoPrice: totals.NoPrice, BelowCost: totals.BelowCost,
		CostValue: totals.CostValue, RetailValue: totals.RetailValue, Categories: categories,
	}
	return nil
}

// nextOffset is where the page after one of n products starting at offset
// starts, or 0 when that was the last.
func nextOffset(offset, n, found int) int {
	if n == 0 || offset+n >= found {
		return 0
	}
	return offset + n
}

// addAges marks age-restricted products with their 18+ or 21+ badge (#1166).
func (h *ProductsHandler) addAges(r *http.Request, rows []render.ProductRow) {
	if h.Online == nil || len(rows) == 0 {
		return
	}
	ages, err := repository.RestrictedProductAges(r.Context(), h.Online, workspaceID(r))
	if err != nil {
		log.Println("❌ RestrictedProductAges error:", err)
		return
	}
	for i := range rows {
		rows[i].MinAge = ages[rows[i].ID]
	}
}

// rows answers GET /products/rows with a page of the product list as HTML,
// for a catalog too large to send whole (#1391): ?q= searches, ?show= is
// active, inactive, restock, uncounted, nophoto, noprice or belowcost, ?category=, ?family=, ?sort= and ?offset= are
// the page's own controls, and ?product= asks for that one product.
func (h *ProductsHandler) rows(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := repository.ProductQuery{
		Text: q.Get("q"), Category: q.Get("category"), Family: q.Get("family"), Show: q.Get("show"), Sort: q.Get("sort"),
	}
	query.Offset, _ = strconv.Atoi(q.Get("offset"))
	query.Offset = max(query.Offset, 0)
	if q.Has("product") {
		id, _ := strconv.Atoi(q.Get("product"))
		query = repository.ProductQuery{IDs: []int{id}}
	}
	if query.Show == repository.ShowBelowCost && !canPrice(r) {
		// Which products are below cost tells a member about cost.
		http.Error(w, "Only an owner or admin can see this list.", http.StatusForbidden)
		return
	}
	products, found, err := h.ProductService.SearchProducts(r.Context(), workspaceID(r), query)
	if err != nil {
		log.Println("❌ SearchProducts error:", err)
		http.Error(w, "The products could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	// The account picks the business's currency (#1581).
	data := &render.RenderData{Account: accountFor(r), ProductsCanSeeCost: canPrice(r), ProductsFound: found}
	data.Products, _ = productRows(r, products)
	data.ProductsNext = nextOffset(query.Offset, len(products), found)
	h.addAges(r, data.Products)
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "product_rows", data)
}

// productThumbURL is the small version of the picture, for lists.
func productThumbURL(p domain.Product) string {
	if u := productImageURL(p); u != "" {
		return u + "&size=thumb"
	}
	return ""
}

// productImageURL versions the URL with the picture's time, so a browser
// may cache it for good and still sees a new picture at once.
func productImageURL(p domain.Product) string {
	if p.ImageUpdatedAt == nil {
		return ""
	}
	return fmt.Sprintf("/products/%d/image?v=%d", p.ID, p.ImageUpdatedAt.UnixMilli())
}

func (h *ProductsHandler) serveImage(w http.ResponseWriter, r *http.Request, id int) {
	if r.URL.Query().Get("size") == "thumb" {
		h.serveThumb(w, r, id)
		return
	}
	img, err := h.ProductService.ProductImage(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrImageNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ ProductImage error:", err)
		http.Error(w, "The picture could not be loaded.", http.StatusInternalServerError)
		return
	}

	setPictureHeaders(w, r, img.ContentType)
	http.ServeContent(w, r, "", img.UpdatedAt.Truncate(time.Second), bytes.NewReader(img.Data))
}

// serveThumb serves the small JPEG used in lists and cards.
func (h *ProductsHandler) serveThumb(w http.ResponseWriter, r *http.Request, id int) {
	thumb, err := h.ProductService.ProductThumb(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrImageNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ ProductThumb error:", err)
		http.Error(w, "The picture could not be loaded.", http.StatusInternalServerError)
		return
	}
	setPictureHeaders(w, r, "image/jpeg")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(thumb))
}

// setPictureHeaders marks a response as a picture that is never run as a
// page, cached for good when its URL is versioned.
func setPictureHeaders(w http.ResponseWriter, r *http.Request, contentType string) {
	hdr := w.Header()
	hdr.Set("Content-Type", contentType)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hdr.Set("Content-Disposition", "inline")
	if r.URL.Query().Get("v") != "" {
		hdr.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		hdr.Set("Cache-Control", "private, no-cache")
	}
}

// maxUploadBody is the most a picture upload may send: the picture plus
// room for the multipart wrapping.
const maxUploadBody = services.MaxProductImageBytes + 64<<10

// readUploadedImage reads the "image" file from a multipart form. ok is
// false (with a reason key) when there is no usable file.
func readUploadedImage(w http.ResponseWriter, r *http.Request) (data []byte, reason string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, "image-large"
		}
		return nil, "image-missing"
	}
	// Large files are spooled to disk while parsing; clean them up once
	// the picture is in memory. Form values stay readable.
	defer r.MultipartForm.RemoveAll()
	file, _, err := r.FormFile("image")
	if err != nil {
		return nil, "image-missing"
	}
	defer file.Close()
	data, err = io.ReadAll(io.LimitReader(file, services.MaxProductImageBytes+1))
	if err != nil {
		return nil, "image-missing"
	}
	if len(data) == 0 {
		return nil, "image-missing"
	}
	if len(data) > services.MaxProductImageBytes {
		return nil, "image-large"
	}
	return data, ""
}

func (h *ProductsHandler) uploadImage(w http.ResponseWriter, r *http.Request, id int) {
	// Where to go back to: the product's sheet, or the photo walk (#1670).
	walk := r.URL.Query().Get("from") == "photograph"
	failed := func(reason string) {
		to := fmt.Sprintf("/products?error=%s&product=%d", reason, id)
		if walk {
			to = walkURL(r.URL.Query(), "error", reason)
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
	data, reason := readUploadedImage(w, r)
	if reason != "" {
		failed(reason)
		return
	}
	_, err := h.ProductService.SetProductImage(r.Context(), workspaceID(r), id, data)
	var ie *services.ImageError
	switch {
	case errors.As(err, &ie):
		failed("image-type")
	case errors.Is(err, services.ErrProductNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ SetProductImage error:", err)
		if walk {
			failed("image-save")
			return
		}
		formProblem(w, r, http.StatusInternalServerError, "The picture wasn't saved", "The picture could not be saved. Your product is unchanged. Please try again in a minute.")
	default:
		log.Printf("✅ Product image saved: product=%d bytes=%d", id, len(data))
		to := fmt.Sprintf("/products?msg=image&product=%d", id)
		if walk {
			to = walkURL(r.URL.Query(), "saved", "1")
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

func (h *ProductsHandler) removeImage(w http.ResponseWriter, r *http.Request, id int) {
	err := h.ProductService.RemoveProductImage(r.Context(), workspaceID(r), id)
	switch {
	case errors.Is(err, services.ErrImageNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ RemoveProductImage error:", err)
		http.Error(w, "The picture could not be removed. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, fmt.Sprintf("/products?msg=image-removed&product=%d", id), http.StatusSeeOther)
	}
}

// initial is the first letter of name, upper-cased ("?" when empty).
func initial(name string) string {
	for _, r := range strings.TrimSpace(name) {
		return strings.ToUpper(string(r))
	}
	return "?"
}

// productRows builds the catalog rows and their totals.
func productRows(r *http.Request, products []domain.Product) ([]render.ProductRow, render.ProductsSummary) {
	var (
		rows []render.ProductRow
		sum  render.ProductsSummary
		cats = map[string]bool{}
	)
	for _, p := range products {
		var codes, packs []string
		codes = append(codes, p.Barcodes...)
		for _, pk := range p.Packs {
			codes = append(codes, pk.Barcodes...)
			if pk.SKU != "" {
				codes = append(codes, pk.SKU)
			}
			if pk.Active {
				packs = append(packs, pk.Name)
			}
		}
		row := render.ProductRow{
			Family: p.Family, Variant: p.Variant, Specifications: strings.Join([]string{p.Manufacturer, p.PartNumber, p.AttributeText()}, " "), Brand: p.Brand, Codes: strings.Join(codes, " "), Packs: strings.Join(packs, " · "),
			StatusLabel: productStatusLabel(p.Status),
			ID:          p.ID, SKU: p.SKU, Name: p.Name, Description: p.Description,
			Category: p.Category, Unit: p.Unit, Price: p.Price, Cost: p.Cost,
			StockQuantity: p.StockQuantity, ReorderLevel: p.ReorderLevel,
			Status: p.Status, LowStock: p.NeedsReorder(), OutOfStock: p.OutOfStock(), NotCounted: p.NotCounted, MadeToOrder: p.MadeToOrder, SoldOut: p.SoldOut,
			ImageURL: productImageURL(p), ThumbURL: productThumbURL(p), Initial: initial(p.Name),
		}
		// The template shows these three only to those who may see cost. With
		// prices that include tax, the business keeps the price less the tax.
		kept := keptPrice(r, p.Price, p.Tax)
		row.Margin, row.HasMargin = margin(kept, p.Cost)
		row.Markup, _ = markup(kept, p.Cost)
		row.BelowCost = belowCost(kept, p.Cost)
		switch {
		case p.MadeToOrder:
			row.StockPercent = 100
		case p.StockQuantity <= 0:
			row.StockPercent = 0
		case p.ReorderLevel > 0:
			row.StockPercent = min(100, p.StockQuantity*100/(3*p.ReorderLevel))
			row.StockPercent = max(row.StockPercent, 4)
		default:
			row.StockPercent = 100
		}
		rows = append(rows, row)

		sum.Total++
		if p.Status == domain.ProductStatusActive {
			sum.Active++
		} else {
			sum.Inactive++
		}
		if p.OnReorderList() {
			sum.LowStock++
			if len(sum.LowNames) < 3 {
				sum.LowNames = append(sum.LowNames, p.Name)
			}
		}
		if p.Status == domain.ProductStatusActive && !p.MadeToOrder && p.ReorderLevel <= 0 {
			sum.NoReorderLevel++
		}
		if p.Status == domain.ProductStatusActive && p.NotCounted {
			sum.Uncounted++
		}
		if p.Status == domain.ProductStatusActive {
			if p.ImageUpdatedAt == nil {
				sum.NoPhoto++
			}
			if domain.Cents(p.Price) == 0 {
				sum.NoPrice++
			}
			if row.BelowCost {
				sum.BelowCost++
			}
		}
		if row.OutOfStock {
			sum.OutOfStock++
		}
		if p.StockQuantity > 0 && !p.MadeToOrder {
			sum.CostValue += p.Cost * float64(p.StockQuantity)
			sum.RetailValue += p.Price * float64(p.StockQuantity)
		}
		if c := strings.TrimSpace(p.Category); c != "" && !cats[strings.ToLower(c)] {
			cats[strings.ToLower(c)] = true
			sum.Categories = append(sum.Categories, c)
		}
	}
	sort.Slice(sum.Categories, func(i, j int) bool {
		return strings.ToLower(sum.Categories[i]) < strings.ToLower(sum.Categories[j])
	})
	return rows, sum
}
