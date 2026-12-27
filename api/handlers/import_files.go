package handlers

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"math"
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Product files (#627): /products/import takes an upload, and
// /products/import/{id} is that file from the owner's check to the result.

var importPath = regexp.MustCompile(`^/products/import/([1-9][0-9]{0,17})(?:/(columns|updates|start|undo|menu|made-to-order|rows\.csv))?$`)

const (
	importShown    = 10  // products listed on the check
	importProblems = 100 // rows listed that won't be or weren't added
)

func (h *ImportProductsHandler) refuse(w http.ResponseWriter, r *http.Request, status int, problem string) {
	h.show(w, status, render.ImportProductsView{Stage: "form", Menu: importsMenu(r), Problem: problem, Recent: h.recent(r)})
}

func (h *ImportProductsHandler) upload(w http.ResponseWriter, r *http.Request) {
	const tooLarge = "That file is larger than 10 MB. Split it into smaller files, or remove pictures and columns you don't need."
	r.Body = http.MaxBytesReader(w, r.Body, services.MaxUploadBytes+64<<10)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			h.refuse(w, r, http.StatusRequestEntityTooLarge, tooLarge)
			return
		}
		h.refuse(w, r, http.StatusBadRequest, "Choose an Excel or CSV file to upload.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	f, head, err := r.FormFile("file")
	if err != nil {
		h.refuse(w, r, http.StatusBadRequest, "Choose an Excel or CSV file to upload.")
		return
	}
	defer f.Close()
	id, err := h.Imports.Upload(r.Context(), workspaceID(r), actor(r), filepath.Base(head.Filename), f)
	switch {
	case errors.Is(err, services.ErrImportFile):
		h.refuse(w, r, http.StatusBadRequest, importProblem(err))
	case err != nil:
		log.Printf("❌ product import upload: %v", err)
		h.refuse(w, r, http.StatusServiceUnavailable, "The file could not be saved just now. Nothing was added. Upload it again in a moment.")
	default:
		http.Redirect(w, r, importURL(id), http.StatusSeeOther)
	}
}

func importURL(id int64) string { return fmt.Sprintf("/products/import/%d", id) }

// importProblem is a file error in the owner's words: a sentence.
func importProblem(err error) string {
	msg := strings.TrimPrefix(err.Error(), services.ErrImportFile.Error()+": ")
	if msg != "" {
		msg = "This file can't be used: " + strings.TrimSuffix(msg, ".") + "."
	}
	return msg
}

func (h *ImportProductsHandler) recent(r *http.Request) []render.ImportFileRow {
	if h.Imports == nil {
		return nil
	}
	list, err := h.Imports.Recent(r.Context(), workspaceID(r))
	if err != nil {
		log.Printf("❌ product import list: %v", err)
		return nil
	}
	var out []render.ImportFileRow
	for _, i := range list {
		row := render.ImportFileRow{ID: i.ID, Name: importName(i), When: i.CreatedAt.Format("Jan 2, 2006"), By: i.User.Email}
		switch i.Status {
		case domain.ImportDraft:
			row.Status = "Not added yet"
		case domain.ImportReading:
			row.Status = "Reading the menu"
		case domain.ImportUnread:
			row.Status = "Couldn't be read"
		case domain.ImportDone:
			row.Status, row.Result = "Finished", importCounts(i)
		case domain.ImportFailed:
			row.Status, row.Result = "Stopped partway", fmt.Sprintf("%d of %d rows done", i.Processed(), i.Total)
		case domain.ImportUndone:
			row.Status, row.Result = "Undone", fmt.Sprintf("%d removed", i.Removed)
			if i.Restored > 0 {
				row.Result += fmt.Sprintf(", %d changed back", i.Restored)
			}
		default:
			row.Status = "In progress"
		}
		out = append(out, row)
	}
	return out
}

func importCounts(i domain.ProductImport) string {
	updated := ""
	if i.Updated > 0 {
		updated = fmt.Sprintf("%d updated, ", i.Updated)
	}
	return fmt.Sprintf("%d added, %s%d skipped, %d not added", i.Created, updated, i.Skipped, i.Failed)
}

func importName(i domain.ProductImport) string {
	if i.FileName == "" || i.FileName == "." {
		return "Product file"
	}
	return i.FileName
}

// file serves /products/import/{id} and its actions.
func (h *ImportProductsHandler) file(w http.ResponseWriter, r *http.Request) {
	m := importPath.FindStringSubmatch(r.URL.Path)
	id, _ := strconv.ParseInt(m[1], 10, 64)
	action := m[2]
	read := action == "" || action == "rows.csv"
	if read && r.Method != http.MethodGet && r.Method != http.MethodHead || !read && r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	i, err := h.Imports.Get(r.Context(), workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.unavailable(w, err)
		return
	}
	switch action {
	case "":
		h.showFile(w, r, i, http.StatusOK, "")
	case "rows.csv":
		h.rowsCSV(w, r, i)
	case "menu":
		h.saveMenu(w, r, i)
	case "columns":
		if i.Kind == domain.ImportKindMenu { // its columns are ours
			http.Redirect(w, r, importURL(i.ID), http.StatusSeeOther)
			return
		}
		m := services.ImportMapping{Custom: true, Update: h.Imports.Updates(i), NoHeader: r.PostFormValue("noHeader") == "1", Columns: map[string]int{}}
		for _, f := range services.ImportFields {
			if c, err := strconv.Atoi(r.PostFormValue(f.Key)); err == nil && c >= 0 {
				m.Columns[f.Key] = c
			}
		}
		h.after(w, r, i, h.Imports.SetColumns(r.Context(), i.WorkspaceID, i.ID, m))
	case "updates":
		fields := map[string]bool{}
		for _, f := range services.ImportUpdatable {
			fields[f] = r.PostFormValue("update-"+f) == "1"
		}
		fields[services.ImportUpdateOnly] = r.PostFormValue("update-"+services.ImportUpdateOnly) == "1"
		h.after(w, r, i, h.Imports.SetUpdates(r.Context(), i, fields))
	case "made-to-order":
		// "Is this a food menu, made to order?" for the whole file (#1432).
		// "menu" is the menu read from a page or photos (#1103).
		switch r.PostFormValue("menu") {
		case "yes":
			h.after(w, r, i, h.Imports.SetMenu(r.Context(), i, true))
		case "no":
			h.after(w, r, i, h.Imports.SetMenu(r.Context(), i, false))
		default:
			http.Redirect(w, r, importURL(i.ID), http.StatusSeeOther)
		}
	case "start":
		revision, _ := strconv.Atoi(r.PostFormValue("revision"))
		h.after(w, r, i, h.Imports.Start(r.Context(), i, revision, r.PostFormValue("seen"), r.PostFormValue("free") == "1"))
	case "undo":
		h.after(w, r, i, h.Imports.Undo(r.Context(), i.WorkspaceID, i.ID))
	}
}

// after goes back to the import's page once an action is saved. A second tap
// finds the import already moved on, and lands on the same page.
func (h *ImportProductsHandler) after(w http.ResponseWriter, r *http.Request, i domain.ProductImport, err error) {
	switch {
	case errors.Is(err, repository.ErrImportBusy):
		h.showFile(w, r, i, http.StatusConflict, "Another import is still being worked on. Wait until it finishes, then try again.")
	case errors.Is(err, services.ErrImportFreeDish):
		h.showFile(w, r, i, http.StatusUnprocessableEntity, "Nothing was done yet. Some products would become dishes made to order that sell for nothing, with no stock limit. Tick the box to confirm that, or put their price in your file and choose to update Selling price.")
	case errors.Is(err, services.ErrImportStale):
		h.showFile(w, r, i, http.StatusConflict, "Some of these products were sold, counted or edited after this page was opened, so nothing was done. The figures below are now up to date. Check them, then approve again soon. For stock, a quiet time works best.")
	case err != nil && !errors.Is(err, repository.ErrImportChanged):
		h.unavailable(w, err)
	default:
		http.Redirect(w, r, importURL(i.ID), http.StatusSeeOther)
	}
}

func (h *ImportProductsHandler) unavailable(w http.ResponseWriter, err error) {
	log.Printf("❌ product import: %v", err)
	http.Error(w, "The import can't be shown right now. Nothing was lost. Try again in a moment.", http.StatusServiceUnavailable)
}

func (h *ImportProductsHandler) showFile(w http.ResponseWriter, r *http.Request, i domain.ProductImport, status int, problem string) {
	v := render.ImportFileView{
		ID: i.ID, Name: importName(i), Status: i.Status, Revision: i.Revision, Problem: problem,
		Total: i.Total, Processed: i.Processed(), Created: i.Created, Skipped: i.Skipped, Failed: i.Failed,
		Removed: i.Removed, Kept: i.Created - i.Removed + i.Updated - i.Restored, Updated: i.Updated, Restored: i.Restored, IsMenu: i.Kind == domain.ImportKindMenu,
	}
	if i.Note != "" {
		v.ReadNotes = strings.Split(i.Note, "\n")
	}
	if i.Total > 0 {
		v.Percent = min(100, 100*v.Processed/i.Total)
	}
	switch i.Status {
	case domain.ImportDraft:
		review, err := h.Imports.Review(r.Context(), i)
		if errors.Is(err, services.ErrImportFile) {
			h.refuse(w, r, http.StatusBadRequest, importProblem(err))
			return
		}
		if err != nil {
			h.unavailable(w, err)
			return
		}
		fillReview(&v, review)
	case domain.ImportDone, domain.ImportFailed:
		rows, err := h.Imports.Problems(r.Context(), i.WorkspaceID, i.ID, importProblems)
		if err != nil {
			h.unavailable(w, err)
			return
		}
		v.MoreNotAdd = i.Skipped + i.Failed
		if v.IsMenu {
			if v.ForSale, err = h.Imports.ForSale(r.Context(), i.WorkspaceID, i.ID); err != nil {
				h.unavailable(w, err)
				return
			}
			v.Drafts = max(0, i.Created-i.Removed-v.ForSale)
		}
		for _, x := range rows {
			v.NotAdding = append(v.NotAdding, render.ImportProductsRow{Line: x.Line, Name: x.Name, SKU: x.SKU, Reason: x.Reason})
		}
	}
	data := &render.RenderData{Title: "Import products • AumKeeper", Page: "importproducts", ImportFile: v}
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.RenderStatus(w, status, "importfile", data)
}

func fillReview(v *render.ImportFileView, review services.ImportReview) {
	for _, l := range review.Menu {
		v.Confirmed = v.Confirmed || l.Confirmed // one tick is for all of them
		if l.Outcome == services.ImportCreate {
			if l.Price == "" {
				v.Unpriced++
			} else {
				v.Priced++
			}
		}
		row := render.ImportMenuRow{Index: l.Index, Name: l.Name, Variant: l.Variant, Price: l.Price, Description: l.Description, Read: l.Read, Reason: l.Reason, Skip: l.Outcome == services.ImportSkip}
		if n := len(v.MenuGroups); n == 0 || v.MenuGroups[n-1].Category != l.Category {
			v.MenuGroups = append(v.MenuGroups, render.ImportMenuGroup{Category: l.Category})
		}
		g := &v.MenuGroups[len(v.MenuGroups)-1]
		g.Rows = append(g.Rows, row)
	}
	v.Source, v.NeedsName, v.NoHeader = review.Source, review.NeedsName, review.Mapping.NoHeader
	// These come from the file, so they can be of any number and length.
	for n, name := range review.Ignored {
		if n == 40 {
			v.Ignored = append(v.Ignored, fmt.Sprintf("and %d more", len(review.Ignored)-n))
			break
		}
		v.Ignored = append(v.Ignored, short(name, 60))
	}
	v.Sheet = short(review.Sheet, 40)
	if len(review.OtherSheets) > 0 {
		for _, n := range review.OtherSheets[:min(len(review.OtherSheets), 20)] {
			v.OtherSheets = append(v.OtherSheets, short(n, 40))
		}
	}
	v.IgnoredCount = len(review.Ignored)
	for _, n := range review.Notes {
		v.Notes = append(v.Notes, short(n, 400))
	}
	v.Create, v.Skip, v.Errors, v.Units, v.Value = review.Create, review.Skip, review.Errors, review.Units, review.Value
	if m := review.Mapping.Menu; m != nil {
		v.Menu = map[bool]string{true: "yes", false: "no"}[*m]
	}
	_, v.MenuColumn = review.Mapping.Columns["madetoorder"]
	var columns []render.ImportColumnChoice
	for _, c := range review.Columns {
		columns = append(columns, render.ImportColumnChoice{Index: c.Index, Name: c.Name})
	}
	for _, f := range services.ImportFields {
		choice := render.ImportFieldChoice{Key: f.Key, Label: f.Label, Chosen: -1, Columns: columns}
		if c, ok := review.Mapping.Columns[f.Key]; ok && c < len(review.Columns) {
			choice.Chosen = c
			choice.Sample = strings.Join(review.Columns[c].Samples, ", ")
		}
		if f.More {
			v.MoreFields = append(v.MoreFields, choice)
		} else {
			v.Fields = append(v.Fields, choice)
		}
	}
	fillChanges(v, review)
	// Rows to fix come before rows that are already in the catalog.
	var skipped []render.ImportProductsRow
	for _, x := range review.Rows {
		if x.Doubt != "" {
			if len(v.Doubts) < importProblems {
				p := x.Product()
				v.Doubts = append(v.Doubts, render.ImportProductsRow{Line: x.Line, Name: x.Name, SKU: x.SKU, Reason: x.Doubt, Price: p.Price, Stock: p.StockQuantity})
			} else {
				v.MoreDoubts++
			}
		}
		row := render.ImportProductsRow{Line: x.Line, Name: x.Name, SKU: x.SKU, Reason: x.Reason}
		switch x.Outcome {
		case services.ImportCreate:
			p := x.Product()
			if p.MadeToOrder {
				v.Dishes++
			}
			if len(v.Adding) < importShown {
				row.Barcode, row.Price, row.Cost, row.Stock, row.MadeToOrder = strings.Join(p.Barcodes, ", "), p.Price, p.Cost, p.StockQuantity, p.MadeToOrder
				v.Adding = append(v.Adding, row)
			}
		case services.ImportUpdate: // listed by fillChanges
		case services.ImportError:
			if len(v.NotAdding) < importProblems {
				v.NotAdding = append(v.NotAdding, row)
			}
		default:
			if len(skipped) < importProblems {
				skipped = append(skipped, row)
			}
		}
	}
	v.NotAdding = append(v.NotAdding, skipped[:min(len(skipped), importProblems-len(v.NotAdding))]...)
	v.MoreAdding = v.Create - len(v.Adding)
	v.MoreNotAdd = v.Skip + v.Errors - len(v.NotAdding)
}

// fillChanges lists what happens to products already in the catalog, the
// likely mistakes first: names that have nothing in common, then the
// largest changes.
func fillChanges(v *render.ImportFileView, review services.ImportReview) {
	v.Matched, v.Update, v.UpdateOnly, v.Digest = review.Matched, review.Update, review.Only, review.Digest()
	on := review.Mapping.Update
	v.ShowsOnline = on["name"] || on["description"] || on["category"]
	counts := map[string]int{}
	onRecord, fromFile, units := 0, 0, int64(0) // dishes stocked again, by where their count comes from
	for _, x := range review.Rows {
		if x.Outcome != services.ImportUpdate {
			continue
		}
		for _, t := range x.Change.Texts() {
			counts[t.Key]++
		}
		for f, c := range map[string]*[2]int64{"price": x.Change.Price, "cost": x.Change.Cost, "stock": x.Change.Stock} {
			if c != nil {
				counts[f]++
			}
		}
		if c := x.Change.MadeToOrder; c != nil {
			counts["madetoorder"]++
			switch {
			case c[1]:
				v.ToDishes++
			case x.Change.Counted != nil:
				v.ToStocked++
				onRecord++
				units += *x.Change.Counted
			default:
				v.ToStocked++
				fromFile++
			}
		}
	}
	v.StockedNote = stockedNote(v.ToStocked, onRecord, fromFile, units)
	if free := review.FreeDishes(); len(free) > 0 {
		v.FreeDishes, v.FreeNames = len(free), someNames(free, 3)
		// Every one of them, name and SKU, whatever the cap on the changes
		// listed below (review of #1783, #1432): the owner's tick covers them all.
		v.FreeList = make([]render.ImportNamed, 0, len(free))
		for _, x := range review.Rows {
			if x.Outcome == services.ImportUpdate && x.Change.FreeDish() {
				v.FreeList = append(v.FreeList, render.ImportNamed{Name: short(x.Name, 200), SKU: short(x.SKU, 100)})
			}
		}
	}
	labels := map[string]string{"name": "Name", "brand": "Brand", "description": "Description", "category": "Category", "price": "Selling price", "cost": "Cost", "stock": "Stock on hand", "madetoorder": "Made to order"}
	menu := review.Mapping.Menu != nil && *review.Mapping.Menu
	for _, f := range services.ImportUpdatable {
		c, mapped := review.Mapping.Columns[f]
		if f == "madetoorder" && !mapped && menu {
			// Only the owner's answer says so: there is no column to name.
			v.Updatable = append(v.Updatable, render.ImportUpdateChoice{Key: f, Label: "Made to order, as you answered above", Checked: review.Mapping.Update[f], Count: counts[f]})
			continue
		}
		if mapped || review.Source != "" && f != "madetoorder" {
			label := labels[f]
			for _, from := range review.Columns {
				if mapped && from.Index == c && from.Name != "" {
					label += ", from “" + from.Name + "”"
				}
			}
			v.Updatable = append(v.Updatable, render.ImportUpdateChoice{Key: f, Label: label, Checked: review.Mapping.Update[f], Count: counts[f]})
		}
	}
	type sized struct {
		row  render.ImportChangeRow
		size float64
	}
	var all []sized
	for _, x := range review.Rows {
		if x.Outcome != services.ImportUpdate {
			continue
		}
		one := sized{row: render.ImportChangeRow{Name: x.Name, SKU: x.SKU, Theirs: short(x.Theirs, 200), Unlike: x.Unlike, Archived: x.Archived}}
		if x.Unlike {
			v.Unlike++
			one.size = math.Inf(1) // the likeliest mistake of all
		}
		if x.Change.FreeDish() {
			// Sells at 0 without a stock limit: listed right after those (#1432).
			one.row.Free = true
			one.size = max(one.size, math.MaxFloat64)
		}
		for _, t := range x.Change.Texts() {
			one.row.Figures = append(one.row.Figures, render.ImportFigure{Label: t.Label, Text: true, Was: short(t.Value[0], 200), Now: short(t.Value[1], 200)})
		}
		stocked := false // a dish stocked again: its stock is shown in words
		if c := x.Change.MadeToOrder; c != nil {
			yes := map[bool]string{true: "Yes, no stock kept", false: "No, stock counted"}
			one.row.Figures = append(one.row.Figures, render.ImportFigure{Label: "Made to order", Text: true, Was: yes[c[0]], Now: yes[c[1]]})
			one.size = max(one.size, 1) // a change in how it is sold, listed early
			if stocked = !c[1]; stocked {
				// The stock on record wasn't counted while it was a dish: say
				// which figure counts from now on (#1432).
				switch s := x.Change.Stock; {
				case s != nil:
					one.row.Figures = append(one.row.Figures, render.ImportFigure{Label: "Stock", Text: true,
						Was: unitsOf(s[0]) + " on record, not counted", Now: unitsOf(s[1]) + " from your file, counted"})
				case x.Change.Counted != nil:
					one.row.Figures = append(one.row.Figures, render.ImportFigure{Label: "Stock", Text: true,
						Was: unitsOf(*x.Change.Counted) + " on record, not counted", Now: unitsOf(*x.Change.Counted) + " on record, counted again"})
				}
			}
		}
		for _, f := range []struct {
			label  string
			v      *[2]int64
			amount bool
		}{{"Price", x.Change.Price, true}, {"Cost", x.Change.Cost, true}, {"Stock", x.Change.Stock, false}} {
			if f.v == nil || stocked && !f.amount {
				continue
			}
			fig := render.ImportFigure{Label: f.label, Old: float64(f.v[0]), New: float64(f.v[1]), Amount: f.amount}
			change := math.Abs(fig.New-fig.Old) / max(math.Min(fig.Old, fig.New), 1)
			if f.amount {
				fig.Big = fig.Old > 0 && change > 0.5
				fig.Old, fig.New = fig.Old/100, fig.New/100
			} else {
				// Counts move far more than prices do.
				fig.Big = fig.Old > 0 && (fig.New == 0 || change >= 2 && math.Abs(fig.New-fig.Old) >= 10)
			}
			one.size = max(one.size, change)
			if fig.Big {
				v.BigChanges++
			}
			one.row.Figures = append(one.row.Figures, fig)
		}
		all = append(all, one)
	}
	slices.SortStableFunc(all, func(a, b sized) int { return cmp.Compare(b.size, a.size) })
	for _, x := range all[:min(len(all), importProblems)] {
		v.Changes = append(v.Changes, x.row)
	}
	v.MoreChanges = len(all) - len(v.Changes)
}

// someNames lists the first n names in words, and how many more there are.
func someNames(names []string, n int) string {
	shown := make([]string, 0, n)
	for _, name := range names[:min(len(names), n)] {
		shown = append(shown, short(name, 60))
	}
	if more := len(names) - len(shown); more > 0 {
		return strings.Join(shown, ", ") + " and " + strconv.Itoa(more) + " more"
	}
	if len(shown) == 1 {
		return shown[0]
	}
	return strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
}

// unitsOf is a count of units in words.
func unitsOf(n int64) string {
	if n == 1 {
		return "1 unit"
	}
	return strconv.FormatInt(n, 10) + " units"
}

// stockedNote says, for the dishes that will be stocked again, which stock
// they start counting: what is still on record, or the count in the file
// (#1432). n is all of them.
func stockedNote(n, onRecord, fromFile int, units int64) string {
	who := func(k int) string {
		switch {
		case k != n:
			return strconv.Itoa(k) + " of them"
		case k == 1:
			return "It"
		}
		return "They"
	}
	var says []string
	if onRecord > 0 {
		says = append(says, who(onRecord)+" will count the stock still on record, "+unitsOf(units)+" in all. If that isn't what you have now, put your count in the file's stock column and choose to update Stock on hand.")
	}
	if fromFile > 0 {
		says = append(says, who(fromFile)+" will count the stock in your file instead of what is on record.")
	}
	return strings.Join(says, " ")
}

// short cuts s to n characters.
func short(s string, n int) string {
	if r := []rune(s[:min(len(s), 4*n+4)]); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// rowsCSV downloads the rows that weren't added, with the reasons.
func (h *ImportProductsHandler) rowsCSV(w http.ResponseWriter, r *http.Request, i domain.ProductImport) {
	rows, err := h.Imports.Problems(r.Context(), i.WorkspaceID, i.ID, services.MaxUploadRows)
	if err != nil {
		h.unavailable(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "rows-not-added.csv"}))
	out := csv.NewWriter(w)
	out.Write([]string{"row in your file", "name", "sku", "result", "reason"})
	for _, x := range rows {
		result := "not added"
		if x.Outcome == domain.ImportRowSkipped {
			result = "skipped"
		}
		out.Write([]string{strconv.Itoa(x.Line), csvSafe(x.Name), csvSafe(x.SKU), result, csvSafe(x.Reason)})
	}
	out.Flush()
}
