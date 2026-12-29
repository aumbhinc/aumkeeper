package handlers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

const (
	countFilePath  = "/products/counts/file"
	countSheetPath = "/products/counts/sheet.csv"

	// A count's page shows this many lines; the rest are in its download.
	countLinesShown = 200
	leftLinesShown  = 100

	// countWhen is how a datetime-local field writes a moment.
	countWhen = "2006-01-02T15:04"
)

// allowLongAnswer gives a page that changes thousands of products more time
// than the server's usual limit, so that the owner sees what happened.
func allowLongAnswer(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
}

// file shows the page for a counted file and reads one into a draft count.
// Stock changes only when the draft is posted.
func (h *StockCountHandler) file(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	loc := config.BusinessLocation(r.Context(), h.Location)
	form := &render.CountFileForm{Token: newFormToken(), Zone: loc.String()}
	show := func(status int, problem string) {
		h.render(w, r, status, "Count from a file", render.StockCountView{File: form, Error: problem})
	}
	if r.Method != http.MethodPost {
		form.Adjust = r.URL.Query().Get("kind") == domain.CountAdjustment
		show(http.StatusOK, "")
		return
	}
	// httpsec.BodyLimit already gives an upload the time it needs.
	r.Body = http.MaxBytesReader(w, r.Body, 2*services.MaxCountFileBytes)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		show(http.StatusBadRequest, "The file could not be read, or it is larger than 10 MB. Split it and count one part at a time.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	form.Adjust = r.PostFormValue("kind") == domain.CountAdjustment
	form.AddRepeats = r.PostFormValue("repeats") == "add"
	form.Pasted, form.When, form.Now = r.PostFormValue("list"), r.PostFormValue("when"), r.PostFormValue("counted")
	form.Note, _ = cutText(strings.TrimSpace(r.PostFormValue("note")), 300)
	if t := r.PostFormValue("token"); t != "" && len(t) <= 64 {
		form.Token = t
	}
	draft := repository.StockCountDraft{Kind: domain.CountShelf, Note: form.Note, Token: form.Token, Since: -1}
	if form.Adjust {
		draft.Kind = domain.CountAdjustment
	}

	var src io.Reader = strings.NewReader(form.Pasted)
	f, info, err := r.FormFile("file")
	if err == nil && info.Size > 0 {
		defer f.Close()
		if strings.TrimSpace(form.Pasted) != "" {
			show(http.StatusUnprocessableEntity, "You pasted a list and chose a file. Send one at a time: clear the list and choose the file again.")
			return
		}
		src = f
		draft.Source, _ = cutText(path.Base(strings.ReplaceAll(info.Filename, "\\", "/")), 200)
	} else if strings.TrimSpace(form.Pasted) == "" {
		show(http.StatusUnprocessableEntity, "Choose a file, or paste your list.")
		return
	} else {
		draft.Source = "a pasted list"
	}

	// Read before the products are: a sale in between is then asked about.
	ctx, ws := r.Context(), workspaceID(r)
	unavailable := func(err error) {
		log.Printf("❌ stock count file: workspace %d: %v", ws, err)
		show(http.StatusInternalServerError, "The count could not be saved. Nothing was changed. Please try again.")
	}
	if !form.Adjust {
		// Never assumed: a sale since the count would be lost without a word.
		switch form.Now {
		case "now":
			draft.Since, err = repository.LatestStockMovement(ctx, h.DB, ws)
		case "earlier":
			at, bad := time.ParseInLocation(countWhen, form.When, loc)
			if bad != nil {
				show(http.StatusUnprocessableEntity, "Enter the date and time you counted.")
				return
			}
			if at.After(time.Now()) {
				show(http.StatusUnprocessableEntity, "The time you counted is in the future. Check the date and time.")
				return
			}
			draft.CountedAt = at
			draft.Since, err = repository.StockMovementAt(ctx, h.DB, ws, at)
		default:
			show(http.StatusUnprocessableEntity, "Say when you counted, so that sales and deliveries since then are kept.")
			return
		}
		if err != nil {
			unavailable(err)
			return
		}
	}
	products, err := repository.CountProducts(ctx, h.DB, ws)
	if err != nil {
		unavailable(err)
		return
	}
	read, err := services.ReadCountUpload(ctx, src, products, services.CountFileOptions{Kind: draft.Kind, AddRepeats: form.AddRepeats})
	if errors.Is(err, services.ErrCountFile) {
		show(http.StatusUnprocessableEntity, strings.TrimPrefix(err.Error(), services.ErrCountFile.Error()+": "))
		return
	}
	if err != nil {
		unavailable(err)
		return
	}
	if len(read.Numbers) == 0 {
		problem := "Nothing in the file could be used, so there is nothing to check."
		if read.LeftOut.Blank > 0 && len(read.LeftOut.Rows) == 0 {
			problem = "No product in the file has a number. A blank means it wasn't counted; write 0 when there are none."
		}
		for _, p := range read.LeftOut.Rows[:min(3, len(read.LeftOut.Rows))] {
			problem += fmt.Sprintf(" Line %d: %s", p.Line, p.Why)
		}
		if read.LeftOut.Hidden > 0 {
			problem += " Rows hidden or filtered out in Excel are not read."
		}
		show(http.StatusUnprocessableEntity, problem)
		return
	}
	draft.Numbers, draft.LeftOut = read.Numbers, read.LeftOut
	id, err := repository.SaveStockCount(ctx, h.DB, ws, draft, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		show(http.StatusConflict, "Your products changed while the file was read. Nothing was saved. Send it again.")
	case err != nil:
		unavailable(err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/products/counts/%d", id), http.StatusSeeOther)
	}
}

func cutText(s string, n int) (string, bool) {
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n]), true
	}
	return s, false
}

// summarize adds the totals, what the file left out and what an undo would
// do, and keeps the lines a person has to look at.
func (h *StockCountHandler) summarize(r *http.Request, cv *render.CountReview, c domain.StockCount) error {
	cv.Adjust, cv.Undo = c.Kind == domain.CountAdjustment, c.Kind == domain.CountUndo
	cv.Source, cv.Left, cv.Undoes, cv.UndoneBy = c.Source, c.LeftOut, c.Undoes, c.UndoneBy
	cv.LeftRows = c.LeftOut.Rows[:min(leftLinesShown, len(c.LeftOut.Rows))]
	cv.Total = len(c.Lines)
	var value float64
	moved := false
	for _, l := range c.Lines {
		d := l.Variance()
		if l.AppliedChange != nil {
			d = *l.AppliedChange
			moved = moved || d != 0
		}
		if d == 0 {
			continue
		}
		cv.Differ++
		if d > 0 {
			cv.Up += d
		} else {
			cv.Down -= d
		}
		if l.Cost > 0 {
			value += float64(d) * l.Cost
		} else {
			cv.NoCost++
		}
	}
	if cv.Differ > cv.NoCost {
		cents := int64(value*100 + 0.5)
		if value < 0 {
			cents = int64(value*100 - 0.5)
		}
		cv.Value = signedAmount(businessCurrency(r), cents)
	}
	if len(cv.Lines) > countLinesShown {
		weight := func(l render.CountLineRow) int {
			switch {
			case l.Stale:
				return 0
			case l.Changed:
				return 1
			case l.Negative || l.Positive:
				return 2
			}
			return 3
		}
		slices.SortStableFunc(cv.Lines, func(a, b render.CountLineRow) int { return weight(a) - weight(b) })
		cv.More = len(cv.Lines) - countLinesShown
		cv.Lines = cv.Lines[:countLinesShown]
	}
	if cv.Source != "" && c.Kind == domain.CountShelf && len(c.Lines) > 0 {
		cv.AsOf = c.Lines[0].CountedAt.In(config.BusinessLocation(r.Context(), h.Location)).Format("Mon, Jan 2, 3:04 PM")
	}
	zeros := 0
	if c.Kind == domain.CountShelf {
		for _, l := range c.Lines {
			if l.AppliedChange != nil && *l.AppliedChange == 0 && l.Counted == 0 {
				zeros++
			}
		}
	}
	cv.CanUndo = c.Status == domain.CountPosted && !cv.Undo && c.UndoneBy == 0 && (moved || zeros > 0)
	if cv.CanUndo && r.URL.Query().Get("undo") != "" {
		plan, err := repository.PlanUndo(r.Context(), h.DB, workspaceID(r), c.ID)
		if err != nil {
			return err
		}
		cv.UndoPlan = &render.CountUndoPlan{Zeros: zeros, Seen: repository.UndoSeen(plan)}
		for _, l := range plan {
			switch {
			case l.Left == "":
				cv.UndoPlan.Back++
			case len(cv.UndoPlan.Left) < leftLinesShown:
				cv.UndoPlan.Left = append(cv.UndoPlan.Left, l)
			default:
				cv.UndoPlan.More++
			}
		}
	}
	return nil
}

// acted answers leaving out products or undoing.
func (h *StockCountHandler) acted(w http.ResponseWriter, r *http.Request, id int, err error, next string) {
	switch {
	case err == nil:
		http.Redirect(w, r, next, http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrCountClosed):
		http.Redirect(w, r, fmt.Sprintf("/products/counts/%d?done=already", id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrCountNotPosted):
		h.review(w, r, id, http.StatusConflict, "Only a posted count can be undone.")
	case errors.Is(err, repository.ErrNothingToUndo):
		h.review(w, r, id, http.StatusConflict, "Nothing can be put back: these products were counted again, or sold, since. Nothing was changed.")
	case errors.Is(err, repository.ErrUndoChanged):
		r.URL.RawQuery = "undo=1" // show what it would do now
		h.review(w, r, id, http.StatusConflict, "Stock changed, so undoing would do something else than the page said. Nothing was changed. Check it below, then choose Undo again.")
	default:
		log.Println("❌ Stock count action:", err)
		h.review(w, r, id, http.StatusInternalServerError, "That could not be done. Nothing was changed. Please try again.")
	}
}

// countCSV starts a download that Excel reads as it is.
func countCSV(w http.ResponseWriter, name string) func(cells ...string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = io.WriteString(w, "\uFEFF")
	cw := csv.NewWriter(w)
	return func(cells ...string) {
		for i := range cells {
			cells[i] = export.Cell(cells[i])
		}
		_ = cw.Write(cells)
		cw.Flush()
	}
}

// sheet is every active product that keeps stock, to count on. Counted is empty, and what is
// left empty is not counted.
func (h *StockCountHandler) sheet(w http.ResponseWriter, r *http.Request) {
	products, err := repository.CountProducts(r.Context(), h.DB, workspaceID(r))
	if err != nil {
		log.Println("❌ Stock count sheet:", err)
		http.Error(w, "The count sheet is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	line := countCSV(w, "aumkeeper-count-sheet.csv")
	line(slices.Clone(services.CountSheetColumns)...)
	for _, p := range products {
		if !p.Active || p.MadeToOrder {
			continue
		}
		barcode, expected := "", strconv.Itoa(p.Stock)
		for _, c := range p.Codes {
			if c.PackID == 0 {
				barcode = c.Code
				break
			}
		}
		if p.NotCounted {
			expected = "Not counted yet"
		}
		var packs []string
		for _, k := range p.Packs {
			packs = append(packs, fmt.Sprintf("%s = %d", k.Name, k.Units))
		}
		line(barcode, p.SKU, p.Name, p.Category, expected, "", "", strings.Join(packs, "; "))
	}
}

// download sends all of a count's lines, or the lines it left out.
func (h *StockCountHandler) download(w http.ResponseWriter, r *http.Request, id int, list string) {
	if list != "changes.csv" && list != "left-out.csv" {
		http.NotFound(w, r)
		return
	}
	c, err := repository.GetStockCount(r.Context(), h.DB, workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ Stock count download:", err)
		http.Error(w, "This count is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	line := countCSV(w, fmt.Sprintf("aumkeeper-count-%d-%s", id, list))
	if list == "left-out.csv" {
		line("Code", "Product", "Counted", "Line in the file", "Why")
		for _, p := range c.LeftOut.Rows {
			at := ""
			if p.Line > 0 {
				at = strconv.Itoa(p.Line)
			}
			line(p.Code, p.Name, p.Number, at, p.Why)
		}
		return
	}
	line("SKU", "Product", "Expected", "Counted", "Difference", "Unit cost", "Difference at cost", "Stock changed by")
	for _, l := range c.Lines {
		cost, value, applied := "", "", ""
		if l.Cost > 0 {
			cost, value = moneyText(l.Cost), moneyText(l.Cost*float64(l.Variance()))
		}
		if l.AppliedChange != nil {
			applied = strconv.Itoa(*l.AppliedChange)
		}
		line(l.SKU, l.Name, strconv.Itoa(l.Expected), strconv.Itoa(l.Counted), strconv.Itoa(l.Variance()), cost, value, applied)
	}
}
