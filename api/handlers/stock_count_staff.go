package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Staff count, an owner or admin approves (#458). A member counts shelves,
// names new barcodes and counts again what they were not sure of. They are
// not shown how many there should be, since a count that only repeats the
// expected number finds nothing. Nothing a member does here changes stock.

// mayCount reports whether the account may use Count stock at all.
func mayCount(a domain.Account) bool {
	return a.Workspace != nil && !a.IsStore() && (a.CanManageTeam() || a.Role == domain.RoleMember)
}

// staffActions are what a member may do with a count they worked on.
var staffActions = map[string]bool{"join": true, "recheck": true, "discard": true}

// workedOn reports whether a count holds something this person counted.
func workedOn(c domain.StockCount, email string) bool {
	if email == "" {
		return false
	}
	if c.CreatedEmail == email {
		return true
	}
	for _, a := range c.Areas {
		if countedBy(a, email) {
			return true
		}
	}
	return false
}

func countedBy(a domain.CountArea, email string) bool {
	for _, by := range strings.Split(a.By, ", ") {
		if by == email {
			return true
		}
	}
	return false
}

// onlyBy reports whether nobody else has a number in the count.
func onlyBy(c domain.StockCount, email string) bool {
	for _, a := range c.Areas {
		if a.By != email {
			return false
		}
	}
	return c.CreatedEmail == email
}

// staffMay checks an action of a member, and answers the request when it is
// refused.
func (h *StockCountHandler) staffMay(w http.ResponseWriter, r *http.Request, acct domain.Account, id int) bool {
	action, email := r.PostFormValue("action"), acct.User.Email
	if !staffActions[action] {
		http.Error(w, "An owner or admin checks the count and changes the stock.", http.StatusForbidden)
		return false
	}
	c, err := repository.GetStockCount(r.Context(), h.DB, workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) || err == nil && !workedOn(c, email) {
		http.NotFound(w, r)
		return false
	}
	if err != nil {
		log.Println("❌ Stock count staff:", err)
		http.Error(w, "This count is unavailable right now. Please try again.", http.StatusInternalServerError)
		return false
	}
	switch action {
	case "discard":
		if !onlyBy(c, email) {
			h.review(w, r, id, http.StatusForbidden, "Someone else counted here too, so only an owner or admin can discard this count.")
			return false
		}
	case "recheck":
		area, _ := strconv.ParseInt(r.PostFormValue("area"), 10, 64)
		for _, a := range c.Areas {
			if a.ID == area && !countedBy(a, email) {
				h.review(w, r, id, http.StatusForbidden, fmt.Sprintf("%s was counted by someone else. They, an owner or an admin can change its numbers.", a.Name))
				return false
			}
		}
	case "join":
		// Someone else's numbers are not a member's to replace.
		if r.PostFormValue("replace") != "1" {
			break
		}
		into, _ := strconv.Atoi(r.PostFormValue("into"))
		if !h.ownAreas(r, c, into, r.PostFormValue("area"), email) {
			h.review(w, r, id, http.StatusForbidden, "Someone else counted that area. Ask an owner or admin to replace its numbers. This count is saved below.")
			return false
		}
	}
	return true
}

// ownAreas reports whether the areas of count into that c would replace were
// counted by this person alone.
func (h *StockCountHandler) ownAreas(r *http.Request, c domain.StockCount, into int, named, email string) bool {
	target, err := repository.GetStockCount(r.Context(), h.DB, workspaceID(r), into)
	if err != nil {
		return false
	}
	names := map[string]bool{}
	for _, a := range c.Areas {
		names[strings.ToLower(a.Name)] = true
	}
	if len(names) == 0 {
		names[strings.ToLower(repository.CleanArea(named))] = true
	}
	for _, a := range target.Areas {
		if names[strings.ToLower(a.Name)] && a.By != email {
			return false
		}
	}
	return true
}

// recheck saves a number that was counted again.
func (h *StockCountHandler) recheck(w http.ResponseWriter, r *http.Request, id int) {
	product, _ := strconv.Atoi(r.PostFormValue("product"))
	area, _ := strconv.ParseInt(r.PostFormValue("area"), 10, 64)
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("number")))
	if err != nil || n < 0 || n > 10_000_000 {
		h.review(w, r, id, http.StatusBadRequest, "Enter a whole number of 0 or more.")
		return
	}
	h.acted(w, r, id, repository.RecheckCount(r.Context(), h.DB, workspaceID(r), id, product, area, n),
		fmt.Sprintf("/products/counts/%d?done=rechecked", id))
}

// recheckRows lists the numbers of a draft that must be counted again, each
// in the area it is in. email, when not "", keeps those of one person.
func recheckRows(c domain.StockCount, email string) []render.RecheckRow {
	var out []render.RecheckRow
	mine := map[int64]bool{}
	for _, a := range c.Areas {
		mine[a.ID] = email == "" || countedBy(a, email)
	}
	for _, l := range c.Lines {
		if !l.Unsure {
			continue
		}
		row := render.RecheckRow{ProductID: l.ProductID, Name: l.Name, SKU: l.SKU, Counted: l.Counted}
		if len(l.Areas) == 0 {
			out = append(out, row)
			continue
		}
		for _, a := range l.Areas {
			if a.Unsure && mine[a.ID] {
				row.AreaID, row.Area, row.Counted = a.ID, a.Name, a.Counted
				out = append(out, row)
			}
		}
	}
	return out
}

// staffReview is a count as the person who counted sees it: their numbers,
// without what was expected.
func (h *StockCountHandler) staffReview(w http.ResponseWriter, r *http.Request, c domain.StockCount, cv *render.CountReview, status int, errMsg, email string) {
	cv.Blind, cv.CanDiscard = true, onlyBy(c, email)
	cv.Recheck = recheckRows(c, email)
	if cv.ReplaceInto > 0 && !h.ownAreas(r, c, cv.ReplaceInto, r.PostFormValue("area"), email) {
		cv.ReplaceInto = 0
	}
	for _, l := range c.Lines {
		cv.Lines = append(cv.Lines, render.CountLineRow{ProductID: l.ProductID, Name: l.Name, SKU: l.SKU, Unit: l.Unit,
			Counted: l.Counted, Areas: l.Areas, Missing: missingAreas(c, l), Unsure: l.Unsure})
	}
	h.render(w, r, status, fmt.Sprintf("Stock count #%d", c.ID),
		render.StockCountView{Count: cv, Error: errMsg, Notice: stockCountNotices[r.URL.Query().Get("done")]})
}

// staffRecent is a member's own latest counts, without the differences.
func (h *StockCountHandler) staffRecent(r *http.Request, email string) ([]render.CountSummaryRow, error) {
	recent, err := repository.RecentStockCounts(r.Context(), h.DB, workspaceID(r), 200)
	if err != nil {
		return nil, err
	}
	loc := config.BusinessLocation(r.Context(), h.Location)
	var out []render.CountSummaryRow
	for _, c := range recent {
		if c.By == email && len(out) < 20 {
			out = append(out, render.CountSummaryRow{ID: c.ID, Status: countStatus[c.Status], When: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"),
				By: c.By, Products: c.Products, What: countWhat[c.Kind], JoinedInto: c.JoinedInto})
		}
	}
	return out, nil
}
