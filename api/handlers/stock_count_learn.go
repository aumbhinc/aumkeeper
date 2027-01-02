package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// countLearnPath saves what a barcode nobody knows is, so that the count can
// go on (#458): POST code, and product or name (category, price), and units
// and packName when it is on a carton or pack. It answers as
// /products/lookup does, or {"error": "..."}.
const countLearnPath = "/products/counts/learn"

func (h *StockCountHandler) learn(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	answer := func(status int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(msg string) { answer(http.StatusUnprocessableEntity, map[string]any{"error": msg}) }
	failed := func(err error) {
		log.Println("❌ Stock count learn:", err)
		answer(http.StatusInternalServerError, map[string]any{"error": "That could not be saved. Please try again."})
	}
	if h.Products == nil {
		answer(http.StatusServiceUnavailable, map[string]any{"error": "Products are unavailable right now."})
		return
	}
	ctx, ws := r.Context(), workspaceID(r)
	in := services.LearnInput{Code: r.PostFormValue("code"), Name: r.PostFormValue("name"), Category: r.PostFormValue("category"),
		PackName: r.PostFormValue("packName"), Units: 1}
	in.ProductID, _ = strconv.Atoi(r.PostFormValue("product"))
	if r.PostFormValue("kind") == "pack" {
		in.Units, _ = strconv.Atoi(strings.TrimSpace(r.PostFormValue("units")))
		if in.Units == 1 {
			in.Units = 0 // a pack of 1 is refused, not saved as the item
		}
	}
	if in.ProductID == 0 {
		if typed := strings.TrimSpace(r.PostFormValue("price")); typed != "" && !acct.CanManageTeam() {
			refuse("Only an owner or admin can set a price. Leave it blank.")
			return
		} else if typed != "" {
			plain, err := typedMoney(r, typed)
			if err == nil {
				in.Price, err = strconv.ParseFloat(plain, 64)
			}
			if err != nil {
				refuse("Enter the price as an amount such as 12.50, or leave it blank.")
				return
			}
		}
		// A second product of the same name would split its stock in two.
		name := strings.Join(strings.Fields(in.Name), " ")
		if name != "" {
			same, _, err := repository.CountableProductsPage(ctx, h.DB, ws, repository.CountQuery{Text: name, Limit: 200})
			if err != nil {
				failed(err)
				return
			}
			for _, p := range same {
				if !strings.EqualFold(p.Name, name) {
					continue
				}
				// Unless it is the one this barcode just added.
				if o, found, err := h.Products.ScanCode(ctx, ws, in.Code); err == nil && found && o.ProductID == p.ID {
					continue
				}
				refuse(fmt.Sprintf("You already have %s. Choose it from the list, or add its size or flavor to the name.", p.Name))
				return
			}
		}
	}
	o, err := h.Products.LearnCode(ctx, ws, in, acct.User)
	var bad services.ProductErrors
	var taken *services.CodeTakenError
	switch {
	case errors.As(err, &bad):
		for _, field := range []string{"code", "name", "units", "packName", "category", "price"} {
			if bad[field] != "" {
				refuse(bad[field])
				return
			}
		}
		failed(err)
		return
	case errors.As(err, &taken):
		refuse(taken.Code + " is already in use. Scan it again.")
		return
	case errors.Is(err, services.ErrProductNotFound):
		refuse("That product is no longer in your catalog. Choose another one.")
		return
	case errors.Is(err, services.ErrEditConflict):
		refuse("Someone else just changed that product. Save again.")
		return
	case err != nil:
		failed(err)
		return
	}
	p, err := h.Products.GetProduct(ctx, ws, o.ProductID)
	if err != nil {
		failed(err)
		return
	}
	out := map[string]any{"found": true, "id": p.ID, "name": p.Name, "draft": p.Status == domain.ProductStatusDraft}
	for _, pk := range p.Packs {
		if pk.ID == o.PackID {
			out["pack"], out["units"] = pk.Name, pk.Units
		}
	}
	answer(http.StatusOK, out)
}
