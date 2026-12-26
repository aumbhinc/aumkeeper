package handlers

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicefile"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
	"aumkeeper/internal/sheetimport"
)

// Filling in a purchase from the supplier's invoice file (#1760). The file
// is read in memory, matched to this business's products and forgotten. It
// ends in the same form as an invoice Aum read (fill), and records nothing.

// PurchaseBuyExamplePath downloads a small invoice file to copy.
const PurchaseBuyExamplePath = "/purchasing/buy/example"

const (
	buyFileBytes = services.MaxListBytes // as for a list
	maxLeftText  = 300                   // letters of one left-out line
)

// What the owner says the quantity in the file counts: the form's counts
// field. It stands only where the file itself doesn't say (#1760).
const (
	countsFile  = "file"
	countsCases = "cases"
	countsUnits = "units"
)

// buyCounts is that choice, or "" when it is missing or not one of them.
func buyCounts(r *http.Request) string {
	switch v := r.PostFormValue("counts"); v {
	case countsFile, countsCases, countsUnits:
		return v
	}
	return ""
}

// What that choice settled on the lines filled in, kept for the check screen.
const (
	settledQuantity = "quantity"
	settledCost     = "cost"
	settledBoth     = "both"
)

func buySettled(r *http.Request) string {
	switch v := r.PostFormValue("settled"); v {
	case settledQuantity, settledCost, settledBoth:
		return v
	}
	return ""
}

func isMultipart(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "multipart/form-data"
}

func (h *PurchaseBuyHandler) example(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="aumkeeper-invoice.csv"`)
	_ = csv.NewWriter(w).WriteAll([][]string{
		{"Barcode", "Description", "Cases", "Units in a case", "Case cost", "Line total"},
		{"", services.ListTemplateRow, "2", "12", "25.00", "50.00"},
	})
}

// file answers POST action=file: the form filled in from the uploaded file,
// or the empty form with why the file can't be used.
func (h *PurchaseBuyHandler) file(w http.ResponseWriter, r *http.Request) {
	counts := ""
	refuse := func(status int, msg string) {
		h.form(w, r, status, msg, render.PurchaseBuyView{Token: newFormToken(), OfferFile: true, Counts: counts})
	}
	const tooLarge = "That file is larger than 2 MB, so nothing was taken from it. Remove pictures and the columns you don't need, or split it."
	r.Body = http.MaxBytesReader(w, r.Body, buyFileBytes+64<<10)
	err := r.ParseMultipartForm(buyFileBytes + 64<<10)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		if over := new(http.MaxBytesError); errors.As(err, &over) {
			refuse(http.StatusRequestEntityTooLarge, tooLarge)
			return
		}
		refuse(http.StatusBadRequest, "The file didn't arrive in full. Choose it again.")
		return
	}
	if r.PostFormValue("action") != "file" {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	if counts = buyCounts(r); counts == "" && r.PostFormValue("counts") != "" {
		refuse(http.StatusBadRequest, "Say what the quantity in the file counts: what the file says, cases or single units.")
		return
	}
	counts = cmp.Or(counts, countsFile) // a page from before there was a choice
	f, _, err := r.FormFile("file")
	if err != nil {
		refuse(http.StatusBadRequest, "Choose the invoice's CSV or Excel file first.")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, buyFileBytes+1))
	if err != nil {
		refuse(http.StatusBadRequest, "The file could not be read. Choose it again.")
		return
	}
	if len(data) > buyFileBytes {
		refuse(http.StatusRequestEntityTooLarge, tooLarge)
		return
	}
	sheets, err := sheetimport.ReadContext(r.Context(), data)
	if errors.Is(err, sheetimport.ErrTooManyRows) {
		refuse(http.StatusUnprocessableEntity, fmt.Sprintf("This file has more than 10,000 lines, and one purchase can have at most %d. Nothing was taken from it.", invoicefile.MaxLines))
		return
	}
	if errors.Is(err, sheetimport.ErrUnreadable) {
		refuse(http.StatusUnprocessableEntity, "This file can't be used: "+strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": ")+". Nothing was taken from it.")
		return
	}
	if err != nil {
		h.unavailable(w, "read file", err)
		return
	}
	inv, err := invoicefile.Read(sheets, businessCurrency(r), map[string]invoicefile.Counts{countsCases: invoicefile.Cases, countsUnits: invoicefile.Units}[counts])
	if err != nil {
		refuse(http.StatusUnprocessableEntity, err.Error())
		return
	}
	products, err := repository.NewProductRepository(repository.New(h.Pool)).List(r.Context(), workspaceID(r))
	if err != nil {
		h.unavailable(w, "match file", err)
		return
	}

	v := render.PurchaseBuyView{FromFile: true, Counts: counts, SupplierName: inv.Supplier, Invoice: inv.Invoice}
	if len([]rune(v.Invoice)) > repository.MaxPurchaseInvoice {
		v.Invoice = ""
	}
	for _, x := range []struct{ what, value string }{{"supplier", v.SupplierName}, {"invoice number", v.Invoice}} {
		if x.value != "" {
			v.Notes = append(v.Notes, fmt.Sprintf("The %s, “%s”, is taken from the top of the file. Check it.", x.what, clip(x.value, 120)))
		}
	}
	read := &render.PurchaseBuyFile{Sheet: clip(inv.Sheet, 40)}
	for _, c := range inv.Columns {
		read.Columns = append(read.Columns, render.PurchaseBuyColumn{Use: c.Use, Heading: clip(c.Heading, 60)})
	}
	read.NotUsed, read.OtherSheets, read.Discounts = clipList(inv.NotUsed), clipList(inv.OtherSheets), clipList(inv.Discounts)
	// Every line's product, whatever else is wrong with it: a purchase holds a
	// product once, so one on several lines is the owner's to add up.
	matches, on := make([]assistant.SupplierMatch, len(inv.Lines)), map[int][]string{}
	for i, l := range inv.Lines {
		matches[i] = matchFileLine(products, l)
		if m := matches[i]; len(m.Products) == 1 && !l.Aside {
			on[m.Products[0].ID] = append(on[m.Products[0].ID], strconv.Itoa(l.Row))
		}
	}
	sum, byQuantity, byCost := int64(0), false, false
	for i, l := range inv.Lines {
		m := matches[i]
		why := l.Problem
		if why == "" {
			why = noFileMatch(l, m)
		}
		if len(m.Products) == 1 && !l.Aside && len(on[m.Products[0].ID]) > 1 {
			rows := on[m.Products[0].ID]
			twice := fmt.Sprintf("%s is on lines %s of the file, and a purchase can hold a product only once. Put them on one line", clip(m.Products[0].Name, 40), strings.Join(rows[:min(len(rows), 8)], ", "))
			if why == "" || l.Undecided {
				why = twice
			} else {
				why += ". " + twice
			}
		} else if l.Undecided {
			// What the owner's word would bring in.
			read.Undecided++
			fits := func(c invoicefile.Counts) int {
				x := l.As(c)
				// Only the product found is looked at again.
				if x.Problem == "" && noFileMatch(x, matchFileLine(m.Products, x)) == "" {
					return 1
				}
				return 0
			}
			read.AsCases += fits(invoicefile.Cases)
			read.AsUnits += fits(invoicefile.Units)
		}
		if why != "" {
			v.LeftOut = append(v.LeftOut, fileLineText(l, why))
			continue
		}
		row := render.PurchaseBuyLine{ProductID: m.Products[0].ID, Item: buyLabel(m.Products[0]), Units: strconv.Itoa(l.Units), Cost: plainCents(l.Cents)}
		if l.Size > 1 {
			row.CaseUnits = strconv.Itoa(l.Size)
		}
		v.Lines = append(v.Lines, row)
		byQuantity, byCost = byQuantity || l.QuantityByOwner, byCost || l.CostByOwner
		sum += int64(l.Units) * l.Cents
	}
	switch {
	case byQuantity && byCost:
		v.Settled = settledBoth
	case byQuantity:
		v.Settled = settledQuantity
	case byCost:
		v.Settled = settledCost
	}
	read.Lines, read.Filled = len(inv.Lines), len(v.Lines)
	if read.Filled > 0 {
		read.Sum = signedAmount(businessCurrency(r), sum)
	}
	// Choosing again needs the file again, which isn't kept.
	v.File, v.OfferFile = read, read.Undecided > 0
	log.Printf("purchase file: %d lines read, %d filled in", read.Lines, read.Filled)
	h.fill(w, r, v)
}

// matchFileLine finds the products a line of the file could be.
func matchFileLine(products []domain.Product, l invoicefile.Line) assistant.SupplierMatch {
	return assistant.MatchSupplierLine(products, assistant.SupplierLine{Codes: l.Codes, Name: l.Name, Quantity: l.Units, UnitsPerCase: l.Size, CostCents: l.Cents})
}

// noFileMatch is why a line that could be read is still left out, or "".
func noFileMatch(l invoicefile.Line, m assistant.SupplierMatch) string {
	switch len(m.Products) {
	case 0:
		return "no active product has this code or exactly this name"
	case 1:
	default:
		var names []string
		for _, p := range m.Products[:min(len(m.Products), 3)] {
			names = append(names, clip(buyLabel(p), 40))
		}
		return "it fits more than one of your products, such as " + strings.Join(names, " and ")
	}
	// A pack's own code, such as a case's barcode, says that packs arrived.
	// The size still has to come from the file (#1743), so without one, or
	// with another, how many units arrived isn't known.
	if m.Pack != nil && m.Pack.Units != l.Size {
		return fmt.Sprintf("its code is for your %s of %d units, but the file doesn't count it by that pack", clip(m.Pack.Name, 40), m.Pack.Units)
	}
	if m.BelowCost {
		return "its cost isn't below your selling price, as when a case is read as one unit"
	}
	return ""
}

// fileLineText is a left-out line: what the file says, and why.
func fileLineText(l invoicefile.Line, why string) string {
	var what, figures []string
	for _, c := range l.Codes {
		what = append(what, clip(c, 30))
	}
	if l.Name != "" {
		what = append(what, clip(l.Name, 60))
	}
	if l.Quantity != "" {
		figures = append(figures, "how many: "+clip(l.Quantity, 15))
	}
	if l.Cost != "" {
		figures = append(figures, "cost "+clip(l.Cost, 15))
	}
	if l.CaseSize != "" {
		figures = append(figures, clip(l.CaseSize, 15)+" in a case")
	}
	if l.Total != "" {
		figures = append(figures, "total "+clip(l.Total, 15))
	}
	said := strings.Join(what[:min(len(what), 4)], " ")
	if len(figures) > 0 {
		said = strings.TrimSpace(said + " (" + strings.Join(figures, ", ") + ")")
	}
	return clip(fmt.Sprintf("Line %d: %s: %s.", l.Row, said, why), maxLeftText)
}

func clipList(in []string) (out []string) {
	for i, s := range in {
		if i == 20 {
			return append(out, fmt.Sprintf("and %d more", len(in)-i))
		}
		out = append(out, clip(s, 40))
	}
	return out
}
