package handlers

import (
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Photographing the products that have no picture, one after another (#1670):
//
//	GET /products/photograph  the next one; ?after= skips past a product,
//	                          ?q=, ?category= and ?family= narrow the walk
//
// The picture is saved by the product's own upload, POST
// /products/{id}/image, which comes back here when its URL says
// from=photograph. Anyone who can add a picture on a product can do this.
// Nothing here shows cost, and a picture never puts a product online.

// walkURL is the walk's address, keeping what it was narrowed to and where it
// had got to, with name set to value when name is not empty.
func walkURL(from url.Values, name, value string) string {
	to := url.Values{}
	for _, k := range []string{"q", "category", "family", "after"} {
		if v := from.Get(k); v != "" {
			to.Set(k, v)
		}
	}
	if name != "" {
		to.Set(name, value)
	}
	if len(to) == 0 {
		return "/products/photograph"
	}
	return "/products/photograph?" + to.Encode()
}

// walkErrors are what the upload may say went wrong.
var walkErrors = map[string]string{
	"image-missing": "The picture didn’t arrive. Take it again.",
	"image-large":   "Pictures can be up to 5 MB. Take a smaller one.",
	"image-type":    "Choose a JPEG, PNG, GIF or WebP picture, up to 8000 × 8000 pixels.",
	"image-save":    "The picture could not be saved. Your product is unchanged. Please try again in a minute.",
}

func (h *ProductsHandler) photograph(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, _ := strconv.Atoi(q.Get("after"))
	query := repository.ProductQuery{
		Show: repository.ShowNoPhoto, Text: q.Get("q"), Category: q.Get("category"), Family: q.Get("family"), Limit: 1,
	}
	ctx, ws := r.Context(), workspaceID(r)
	products, left, err := h.ProductService.SearchProducts(ctx, ws, query)
	if err == nil && after > 0 {
		query.After = after
		products, _, err = h.ProductService.SearchProducts(ctx, ws, query)
	}
	if err != nil {
		log.Println("❌ photograph error:", err)
		http.Error(w, "The products could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}

	v := render.PhotographView{
		Left: left, Saved: q.Get("saved") != "", Error: walkErrors[q.Get("error")],
		Restart: walkURL(url.Values{"q": q["q"], "category": q["category"], "family": q["family"]}, "", ""),
		Done:    "/products?show=nophoto",
	}
	var narrowed []string
	if t := strings.TrimSpace(query.Text); t != "" {
		narrowed = append(narrowed, "matching “"+t+"”")
	}
	if query.Category != "" {
		narrowed = append(narrowed, "in the category “"+query.Category+"”")
	}
	if query.Family != "" {
		narrowed = append(narrowed, "in the family “"+query.Family+"”")
	}
	v.Filter = strings.Join(narrowed, ", ")
	if len(products) > 0 {
		p := products[0]
		v.ID, v.Name, v.Variant, v.SKU = p.ID, p.Name, p.Variant, p.SKU
		v.Barcodes = strings.Join(p.Barcodes, ", ")
		v.Upload = "/products/" + strconv.Itoa(p.ID) + "/image" +
			strings.TrimPrefix(walkURL(q, "from", "photograph"), "/products/photograph")
		v.Skip = walkURL(q, "after", strconv.Itoa(p.ID))
	}

	data := &render.RenderData{Title: "Photograph products", Page: "products", Photograph: v}
	if acct, ok := AccountFrom(ctx); ok {
		data.Account = accountBar(acct)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "productphotograph", data)
}
