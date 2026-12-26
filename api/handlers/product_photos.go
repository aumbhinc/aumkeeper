package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Adding many product pictures at once (#1652), for the same people who can
// add one on a product:
//
//	GET  /products/photos        choose files, check the matches, save
//	POST /products/photos/match  which product each file name stands for (JSON)
//	POST /products/photos/{id}   save one confirmed picture (JSON)
//
// Nothing is saved by the first two. A picture never changes whether a
// product is in the online store.

// maxPhotoNames is the most file names one match request may ask about; the
// page asks in smaller groups.
const maxPhotoNames = 200

// photos handles /products/photos and below.
func (h *ProductsHandler) photos(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/products/photos")
	switch {
	case rest == "" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.photosPage(w, r)
	case rest == "/match" && r.Method == http.MethodPost:
		h.matchPhotos(w, r)
	case r.Method == http.MethodPost:
		id, err := strconv.Atoi(strings.TrimPrefix(rest, "/"))
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		h.savePhoto(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

func (h *ProductsHandler) photosPage(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "Add photos", Page: "products"}
	totals, err := h.ProductService.ProductTotals(r.Context(), workspaceID(r))
	if err != nil {
		log.Println("❌ ProductTotals error:", err)
		data.ProductsUnavailable = true
	}
	data.ProductsSummary.Total = totals.Total
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.OK(w, "productphotos", data)
}

type photoMatch struct {
	ID         int    `json:"id,omitempty"`
	Product    string `json:"product,omitempty"`
	SKU        string `json:"sku,omitempty"`
	HasPicture bool   `json:"hasPicture,omitempty"`
}

func photoJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func photoProblem(w http.ResponseWriter, status int, message string) {
	photoJSON(w, status, map[string]string{"error": message})
}

func (h *ProductsHandler) matchPhotos(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Names []string `json:"names"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&in); err != nil || len(in.Names) > maxPhotoNames {
		photoProblem(w, http.StatusBadRequest, "These files could not be checked. Choose fewer and try again.")
		return
	}
	products, err := h.ProductService.PhotoMatches(r.Context(), workspaceID(r), in.Names)
	if err != nil {
		log.Println("❌ PhotoMatches error:", err)
		photoProblem(w, http.StatusInternalServerError, "The files could not be checked. Please try again in a minute.")
		return
	}
	out := make([]photoMatch, len(products))
	for i, p := range products {
		if p.ID == 0 {
			continue
		}
		name := p.Name
		if p.Variant != "" {
			name += " · " + p.Variant
		}
		out[i] = photoMatch{ID: p.ID, Product: name, SKU: p.SKU, HasPicture: p.ImageUpdatedAt != nil}
	}
	photoJSON(w, http.StatusOK, map[string]any{"matches": out})
}

// savePhoto saves one file. The form must carry the owner's confirmation
// that the pictures may be used (rights=yes); a picture already there is
// replaced only with replace=yes.
func (h *ProductsHandler) savePhoto(w http.ResponseWriter, r *http.Request, id int) {
	data, reason := readUploadedImage(w, r)
	switch reason {
	case "":
	case "image-large":
		photoProblem(w, http.StatusRequestEntityTooLarge, "Pictures can be up to 5 MB. Choose a smaller one.")
		return
	default:
		photoProblem(w, http.StatusBadRequest, "No picture arrived. Try this file again.")
		return
	}
	if r.PostFormValue("rights") != "yes" {
		photoProblem(w, http.StatusBadRequest, "Tick the box to confirm you may use these pictures.")
		return
	}
	save := h.ProductService.AddProductImage
	if r.PostFormValue("replace") == "yes" {
		save = h.ProductService.SetProductImage
	}
	_, err := save(r.Context(), workspaceID(r), id, data)
	var ie *services.ImageError
	switch {
	case errors.As(err, &ie):
		photoProblem(w, http.StatusUnprocessableEntity, ie.Msg)
	case errors.Is(err, services.ErrPictureExists):
		photoProblem(w, http.StatusConflict, "This product already has a picture, so it was kept.")
	case errors.Is(err, services.ErrProductNotFound):
		photoProblem(w, http.StatusNotFound, "That product is no longer in your list.")
	case err != nil:
		log.Println("❌ save photo error:", err)
		photoProblem(w, http.StatusInternalServerError, "This picture was not saved. Please try again in a minute.")
	default:
		log.Printf("✅ Product image saved: product=%d bytes=%d", id, len(data))
		photoJSON(w, http.StatusOK, map[string]bool{"saved": true})
	}
}
