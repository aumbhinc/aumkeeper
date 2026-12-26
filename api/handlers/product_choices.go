package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// Choices on a dish (#1555): the product page's questions, such as a
// required "Which side?" and optional extras with a price. Owners and
// admins only. Changing them never changes an order already placed.

// choiceLines writes a group's choices one per line, an extra price after a
// plus sign, as the owner edits them.
func choiceLines(g domain.ChoiceGroup, cur currency.Currency) string {
	lines := make([]string, len(g.Choices))
	for i, c := range g.Choices {
		lines[i] = c.Name
		if c.PriceCents > 0 {
			lines[i] += " +" + cur.Plain(c.PriceCents)
		}
	}
	return strings.Join(lines, "\n")
}

// choiceSummary says how a question reads to a customer.
func choiceSummary(g domain.ChoiceGroup) string {
	switch {
	case g.Required:
		return "Customers must choose one."
	case g.MaxPicks == 1:
		return "Optional: customers may choose one."
	case g.MaxPicks > 1:
		return fmt.Sprintf("Optional: customers may choose up to %d.", g.MaxPicks)
	}
	return "Optional: customers may choose any of them."
}

// refusedChoicesKey carries a refused question back to the page, as typed.
type refusedChoicesKey struct{}

// choicesView is the section as saved, with a refused form shown in place
// of the question it was for (or of the empty one) so nothing typed is lost.
func choicesView(r *http.Request, productID int, groups []domain.ChoiceGroup, cur currency.Currency) *render.ProductChoicesView {
	v := &render.ProductChoicesView{Max: len(groups) >= domain.ChoiceGroupsMax, New: render.ChoiceGroupForm{ProductID: productID}}
	refused, isRefused := r.Context().Value(refusedChoicesKey{}).(render.ChoiceGroupForm)
	v.Refused = isRefused
	for _, g := range groups {
		f := render.ChoiceGroupForm{ProductID: productID, ID: g.ID, Name: g.Name, Required: g.Required, Lines: choiceLines(g, cur), Summary: choiceSummary(g)}
		if g.MaxPicks > 0 {
			f.MaxPicks = strconv.Itoa(g.MaxPicks)
		}
		if isRefused && refused.ID == g.ID {
			refused.Summary = f.Summary
			f = refused
		}
		v.Groups = append(v.Groups, f)
	}
	if isRefused && refused.ID == 0 {
		v.New = refused
	}
	for i := range v.Groups {
		v.Groups[i].ProductID = productID
	}
	v.New.ProductID = productID
	return v
}

// parseChoiceGroup reads a question from the form. A choice keeps its ID
// when its name is unchanged, so renaming the question or changing a price
// doesn't make it a new choice.
func parseChoiceGroup(r *http.Request, existing []domain.ChoiceGroup, cur currency.Currency) (domain.ChoiceGroup, render.ChoiceGroupForm, string) {
	form := render.ChoiceGroupForm{
		Name: strings.TrimSpace(r.PostFormValue("name")), Required: r.PostFormValue("kind") == "required",
		MaxPicks: strings.TrimSpace(r.PostFormValue("maxPicks")), Lines: r.PostFormValue("lines"),
	}
	g := domain.ChoiceGroup{Name: form.Name, Required: form.Required}
	if raw := r.PostFormValue("group"); raw != "" {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			return g, form, "That question was not found. Reload the page and try again."
		}
		g.ID, form.ID = id, id
	}
	if !g.Required && form.MaxPicks != "" {
		n, err := strconv.Atoi(form.MaxPicks)
		if err != nil || n < 1 || n > domain.ChoicePicksMax {
			return g, form, fmt.Sprintf("Allow from 1 to %d extras, or leave it empty for any number.", domain.ChoicePicksMax)
		}
		g.MaxPicks = n
	}
	known := map[string]int{}
	for _, eg := range existing {
		if eg.ID == g.ID {
			for _, c := range eg.Choices {
				known[strings.ToLower(c.Name)] = c.ID
			}
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(form.Lines, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		c := domain.Choice{Name: line}
		if i := strings.LastIndex(line, "+"); i >= 0 {
			cents, err := cur.Parse(line[i+1:])
			if err != nil || cents < 0 {
				return g, form, "Write an extra price after a plus sign, such as Cheese +0.75. " + line + " can't be read."
			}
			c.Name, c.PriceCents = strings.TrimSpace(line[:i]), cents
		}
		c.ID = known[strings.ToLower(c.Name)]
		g.Choices = append(g.Choices, c)
	}
	return g, form, domain.ValidChoiceGroup(g)
}

// saveChoices adds or changes one question on the product.
func (h *ProductsHandler) saveChoices(w http.ResponseWriter, r *http.Request, id int) {
	if !canPrice(r) {
		http.Error(w, "Only an owner or admin can change a product's choices.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	ws := workspaceID(r)
	existing, err := repository.ProductChoiceGroups(r.Context(), h.Locations, ws, id)
	if err != nil {
		log.Println("❌ ProductChoiceGroups error:", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "choices", "That could not be saved. Please try again.")
		return
	}
	cur := businessCurrency(r)
	g, form, problem := parseChoiceGroup(r, existing, cur)
	if problem == "" {
		_, err = repository.SaveChoiceGroup(r.Context(), h.Locations, ws, id, g, actor(r))
		var invalid *repository.ErrChoiceGroupInvalid
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if g.ID == 0 {
				http.NotFound(w, r)
				return
			}
			problem = "That question was removed or changed elsewhere. Reload the page and try again."
		case errors.As(err, &invalid):
			problem = invalid.Reason
		case err != nil:
			log.Println("❌ SaveChoiceGroup error:", err)
			h.detail(w, r, id, http.StatusInternalServerError, nil, "choices", "That could not be saved. Please try again.")
			return
		}
	}
	if problem != "" {
		form.Error = problem
		r = r.WithContext(context.WithValue(r.Context(), refusedChoicesKey{}, form))
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "choices", problem)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=choices#choices", id), http.StatusSeeOther)
}

// removeChoices stops asking a question. Orders already placed keep what
// was chosen.
func (h *ProductsHandler) removeChoices(w http.ResponseWriter, r *http.Request, id, groupID int) {
	if !canPrice(r) {
		http.Error(w, "Only an owner or admin can change a product's choices.", http.StatusForbidden)
		return
	}
	err := repository.RemoveChoiceGroup(r.Context(), h.Locations, workspaceID(r), id, groupID, actor(r))
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ RemoveChoiceGroup error:", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "choices", "That could not be removed. Please try again.")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=choices-removed#choices", id), http.StatusSeeOther)
}
