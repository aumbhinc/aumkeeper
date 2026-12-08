package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// maxProductFormBytes caps the add product request body.
const maxProductFormBytes = 16 << 10

type AddProductHandler struct {
	Renderer       *render.Renderer
	ProductService *services.ProductService
}

func NewAddProductHandler(r *render.Renderer, svc *services.ProductService) *AddProductHandler {
	return &AddProductHandler{Renderer: r, ProductService: svc}
}

func (h *AddProductHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {

	case http.MethodGet:
		h.render(w, http.StatusOK, render.ProductFormData{Unit: "each", Status: domain.ProductStatusActive}, nil)

	case http.MethodPost:
		// The longest real form is well under 8 KB; refuse anything far
		// bigger before reading it into memory.
		r.Body = http.MaxBytesReader(w, r.Body, maxProductFormBytes)
		if err := r.ParseForm(); err != nil {
			status := http.StatusBadRequest
			msg := "Invalid form submission"
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				status = http.StatusRequestEntityTooLarge
				msg = "That form is too large. Shorten the description and try again."
			}
			h.render(w, status, render.ProductFormData{Unit: "each", Status: domain.ProductStatusActive}, map[string]string{"form": msg})
			return
		}

		form := render.ProductFormData{
			SKU:           r.FormValue("sku"),
			Name:          r.FormValue("name"),
			Description:   r.FormValue("description"),
			Category:      r.FormValue("category"),
			Unit:          r.FormValue("unit"),
			Price:         strings.TrimSpace(r.FormValue("price")),
			Cost:          strings.TrimSpace(r.FormValue("cost")),
			StockQuantity: strings.TrimSpace(r.FormValue("stockQuantity")),
			ReorderLevel:  strings.TrimSpace(r.FormValue("reorderLevel")),
			Status:        r.FormValue("status"),
		}

		product, fieldErrs := productFromForm(form)
		if len(fieldErrs) > 0 {
			fieldErrs["form"] = "Please fix the highlighted fields."
			h.render(w, http.StatusUnprocessableEntity, form, fieldErrs)
			return
		}

		if h.ProductService == nil {
			http.Error(w, "Products are unavailable right now.", http.StatusServiceUnavailable)
			return
		}
		product.WorkspaceID = workspaceID(r)
		created, err := h.ProductService.CreateProduct(r.Context(), product)
		var fe *services.FieldError
		switch {
		case errors.As(err, &fe):
			errs := map[string]string{fe.Field: fe.Msg}
			if fe.Field != "form" {
				errs["form"] = "Please fix the highlighted fields."
			}
			h.render(w, http.StatusUnprocessableEntity, form, errs)
			return
		case err != nil:
			log.Println("❌ ProductService.CreateProduct error:", err)
			h.render(w, http.StatusInternalServerError, form, map[string]string{"form": "Could not save the product. Please try again."})
			return
		}

		log.Printf("✅ Product created: id=%d sku=%s", created.ID, created.SKU)
		http.Redirect(w, r, "/products", http.StatusSeeOther)

	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

// productFromForm converts the form strings into a Product. Numbers that do
// not parse are reported per field rather than silently treated as 0.
func productFromForm(f render.ProductFormData) (domain.Product, map[string]string) {
	errs := map[string]string{}
	p := domain.Product{
		SKU: f.SKU, Name: f.Name, Description: f.Description,
		Category: f.Category, Unit: f.Unit, Status: f.Status,
	}

	money := func(field, v string) float64 {
		if v == "" {
			return 0
		}
		n, err := strconv.ParseFloat(strings.TrimPrefix(v, "$"), 64)
		if err != nil {
			errs[field] = "Enter an amount such as 12.50"
		}
		return n
	}
	count := func(field, v string) int {
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs[field] = "Enter a whole number"
		}
		return n
	}

	p.Price = money("price", f.Price)
	p.Cost = money("cost", f.Cost)
	p.StockQuantity = count("stockQuantity", f.StockQuantity)
	p.ReorderLevel = count("reorderLevel", f.ReorderLevel)
	return p, errs
}

func (h *AddProductHandler) render(w http.ResponseWriter, status int, form render.ProductFormData, errs map[string]string) {
	if errs == nil {
		errs = map[string]string{}
	}
	h.Renderer.RenderStatus(w, status, "addproduct", &render.RenderData{
		Title:       "Add Product",
		Description: "Create a catalog item",
		Page:        "addproduct",
		ProductForm: form,
		Errors:      errs,
	})
}
