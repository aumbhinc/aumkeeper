package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// openCounts is the open counts that an area can be added to (#458).
func (h *StockCountHandler) openCounts(r *http.Request, loc *time.Location) ([]render.OpenCountRow, error) {
	open, err := repository.OpenStockCounts(r.Context(), h.DB, workspaceID(r))
	if err != nil {
		return nil, err
	}
	var out []render.OpenCountRow
	for _, c := range open {
		names := make([]string, 0, len(c.Areas))
		for _, a := range c.Areas {
			names = append(names, a.Name)
		}
		out = append(out, render.OpenCountRow{ID: c.ID, Areas: strings.Join(names, ", "), By: c.CreatedEmail,
			When: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM")})
	}
	return out, nil
}

// areas fills in where a count was counted, and for a draft the open counts
// it can be added to, or that can be added to it.
func (h *StockCountHandler) areas(r *http.Request, cv *render.CountReview, c domain.StockCount, loc *time.Location) error {
	cv.JoinedInto = c.JoinedInto
	for _, a := range c.Areas {
		cv.Areas = append(cv.Areas, render.CountAreaRow{ID: a.ID, Name: a.Name, By: a.By,
			When: a.At.In(loc).Format("Mon, Jan 2, 3:04 PM"), Products: a.Products, Units: a.Units})
	}
	if c.Status != domain.CountDraft || c.Kind != domain.CountShelf || c.Source != "" {
		return nil
	}
	cv.Area = repository.CleanArea(r.PostFormValue("area"))
	open, err := h.openCounts(r, loc)
	if err != nil {
		return err
	}
	for _, o := range open {
		switch {
		case o.ID < c.ID:
			cv.JoinTo = append(cv.JoinTo, o)
		case o.ID > c.ID:
			cv.JoinFrom = append(cv.JoinFrom, o)
		}
	}
	return nil
}

// missingAreas names the areas of a count that have no number for a product.
func missingAreas(c domain.StockCount, l domain.StockCountLine) string {
	if len(c.Areas) < 2 || len(l.Areas) == 0 {
		return ""
	}
	var out []string
	for _, a := range c.Areas {
		has := false
		for _, la := range l.Areas {
			has = has || la.Name == a.Name
		}
		if !has {
			out = append(out, a.Name)
		}
	}
	return strings.Join(out, ", ")
}

// areaText is "Display 12; Stock room 20" for a download.
func areaText(l domain.StockCountLine) string {
	parts := make([]string, 0, len(l.Areas))
	for _, a := range l.Areas {
		parts = append(parts, fmt.Sprintf("%s %d", a.Name, a.Counted))
	}
	return strings.Join(parts, "; ")
}

// join adds the draft id to the older open count into, and answers with that
// count. When it can't, the draft stays as it is and says why.
func (h *StockCountHandler) join(w http.ResponseWriter, r *http.Request, id, into int, area string, replace bool) {
	err := repository.JoinStockCount(r.Context(), h.DB, workspaceID(r), id, into, area, replace)
	var twice *repository.ErrAreaCounted
	switch {
	case errors.As(err, &twice):
		what := twice.Product
		if n := twice.Products - 1; n == 1 {
			what += " and 1 more product"
		} else if n > 1 {
			what += fmt.Sprintf(" and %d more products", n)
		}
		h.reviewAdding(w, r, id, http.StatusConflict, fmt.Sprintf("%s in count #%d already has a number for %s, so nothing was added. This count is saved below. If you counted %s again, replace those numbers.",
			twice.Area, into, what, twice.Area), into)
	case errors.Is(err, repository.ErrAreaNeeded):
		h.review(w, r, id, http.StatusBadRequest, "Name the area you counted, for example Stock room, then add it.")
	case errors.Is(err, repository.ErrCannotJoin):
		h.review(w, r, id, http.StatusConflict, fmt.Sprintf("Count #%d is no longer open, so nothing was added. This count is saved below.", into))
	case errors.Is(err, repository.ErrTooManyAreas):
		h.review(w, r, id, http.StatusConflict, "A count can have up to 50 areas. Nothing was added.")
	case err != nil && !errors.Is(err, repository.ErrNotFound) && !errors.Is(err, repository.ErrCountClosed):
		log.Println("❌ Stock count join:", err)
		h.review(w, r, id, http.StatusInternalServerError, "The count could not be added. It is saved below. Please try again.")
	default:
		h.acted(w, r, id, err, fmt.Sprintf("/products/counts/%d?done=added", into))
	}
}
