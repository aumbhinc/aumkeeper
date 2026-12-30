package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

// A stock count from a file (#1747). ReadCountFile matches each line to a
// product and turns packs into single units. It never guesses: a line that
// could mean two things is left out and named, and a blank is not a zero.

// MaxCountFileBytes and MaxCountRows limit one file.
const (
	MaxCountFileBytes = MaxUploadBytes
	MaxCountRows      = MaxUploadRows

	maxCounted   = 10_000_000
	maxCountText = 120 // of a cell kept to show an owner
)

// ErrCountFile means the whole file can't be used. The text after it says
// why, in words for the owner.
var ErrCountFile = errors.New("count file")

func countFileError(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCountFile}, a...)...)
}

// CountFileOptions are the owner's choices for a file.
type CountFileOptions struct {
	// Kind is domain.CountShelf or domain.CountAdjustment.
	Kind string
	// AddRepeats adds together lines of one product, for stock counted in
	// two places. Without it they are left out, since one may be a mistake.
	AddRepeats bool
}

// CountFile is what a file says: product ID → single units.
type CountFile struct {
	Numbers map[int]int
	LeftOut domain.CountLeftOut
}

// ReadCountUpload reads a file, or pasted cells, one at a time on this
// machine (see readingFiles).
func ReadCountUpload(ctx context.Context, file io.Reader, products []domain.CountProduct, o CountFileOptions) (CountFile, error) {
	done, err := readSlot(ctx)
	if err != nil {
		return CountFile{}, err
	}
	defer done()
	src, err := io.ReadAll(io.LimitReader(file, MaxCountFileBytes+1))
	if err != nil {
		return CountFile{}, fmt.Errorf("read count file: %w", err)
	}
	if len(src) > MaxCountFileBytes {
		return CountFile{}, countFileError("The file is larger than 10 MB. Split it and count one part at a time.")
	}
	sheets, err := sheetimport.ReadContext(ctx, src)
	if errors.Is(err, sheetimport.ErrUnreadable) {
		return CountFile{}, countFileError("The file could not be read: %s.", strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": "))
	}
	if err != nil {
		return CountFile{}, err
	}
	return PlanCountFile(sheets, products, o)
}

// countHeadings are the column names a counted file may use.
var countHeadings = map[string]string{
	"barcode": "barcode", "barcodes": "barcode", "bar code": "barcode", "barcode number": "barcode", "upc": "barcode", "upc code": "barcode", "ean": "barcode", "gtin": "barcode", "scan code": "barcode", "upc ean": "barcode",
	"sku": "sku", "sku number": "sku", "item number": "sku", "item no": "sku", "item code": "sku", "product code": "sku", "product number": "sku", "plu": "sku",
	"code": "code", "sku or barcode": "code", "barcode or sku": "code",
	"product": "name", "products": "name", "name": "name", "item": "name", "item name": "name", "product name": "name", "title": "name", "product title": "name",

	"counted": "counted", "count": "counted", "physical count": "counted", "stock count": "counted", "actual": "counted", "actual count": "counted", "counted quantity": "counted", "quantity counted": "counted", "qty counted": "counted", "counted qty": "counted",
	"quantity": "quantity", "qty": "quantity",
	"on hand": "stock", "stock": "stock", "stock on hand": "stock", "quantity on hand": "stock", "qty on hand": "stock", "in stock": "stock", "current stock": "stock", "stock quantity": "stock", "inventory": "stock",
	"change": "change", "adjustment": "change", "adjust": "change", "adjust by": "change", "add or take away": "change", "stock change": "change",

	"counted in": "unit", "unit": "unit", "uom": "unit", "unit of measure": "unit", "pack": "unit", "pack name": "unit",
	"cases": "cases", "full cases": "cases", "case count": "cases", "cases counted": "cases",
	"loose": "loose", "loose units": "loose", "units": "loose", "singles": "loose", "single units": "loose", "eaches": "loose", "each": "loose",
}

// CountSheetColumns are the columns of the sheet an owner downloads to count
// on. Those in countSheetOnly are there to help the person counting.
var (
	CountSheetColumns = []string{"Barcode", "SKU", "Product", "Category", "Expected", "Counted", "Counted in", "Packs"}
	countSheetOnly    = map[string]bool{"category": true, "expected": true, "packs": true}
)

// countColumns is where each kind of column is in the file, -1 when absent.
type countColumns struct {
	row    int // index of the heading row
	kinds  []string
	number int  // the column with the number, or -1 when cases and loose units say it
	loose  bool // that column counts single units, so never packs
	unused []string
}

func (c countColumns) at(kind string) int { return slices.Index(c.kinds, kind) }

// numberKinds are the columns that can hold the number, the plainest first:
// a sheet with "On hand" and "Counted" was counted into "Counted".
var numberKinds = map[string][]string{
	domain.CountShelf:      {"counted", "quantity", "stock"},
	domain.CountAdjustment: {"change", "quantity"},
}

// readCountColumns finds the heading row in a sheet's first rows. ok is false
// when no row names a product column; a named one without a number is an
// error that says so.
func readCountColumns(s sheetimport.Sheet, kind string) (c countColumns, ok bool, err error) {
	for i := range min(len(s.Rows), 10) {
		cells := s.Rows[i].Cells
		c = countColumns{row: i, kinds: make([]string, len(cells)), number: -1}
		seen := map[string]string{}
		for j, h := range cells {
			k := countHeadings[sheetimport.NormalizeHeader(h)]
			if k != "" && seen[k] != "" {
				return c, false, countFileError("Two columns could be the same thing: %q and %q. Rename or remove one.", seen[k], h)
			}
			c.kinds[j] = k
			if k != "" {
				seen[k] = h
			}
		}
		if seen["barcode"]+seen["sku"]+seen["code"]+seen["name"] == "" || len(seen) < 2 {
			continue
		}
		chosen := ""
		for _, k := range numberKinds[kind] {
			if seen[k] != "" {
				chosen = k
				break
			}
		}
		switch {
		case seen["cases"] != "" && chosen != "":
			return c, false, countFileError("The file has %q and %q, and it isn't clear whether one includes the other. Name the single units \"Loose units\", or keep one column.", seen["cases"], seen[chosen])
		case seen["cases"] != "":
		case chosen != "":
			c.number = c.at(chosen)
		case seen["loose"] != "":
			c.number, c.loose = c.at("loose"), true
		case kind == domain.CountShelf && seen["change"] != "":
			return c, false, countFileError("The file has a %q column. To add or take away, choose \"Changes to add or take away\".", seen["change"])
		case kind == domain.CountAdjustment:
			return c, false, countFileError("No column says how much to add or take away. Name it \"Change\". For what is on the shelf, choose \"What I counted\".")
		default:
			return c, false, countFileError("No column has the numbers. Name it \"Counted\".")
		}
		for j, h := range cells {
			k := c.kinds[j]
			if j == c.number || slices.Contains([]string{"barcode", "sku", "code", "name", "unit", "cases"}, k) || k == "loose" && seen["cases"] != "" {
				continue
			}
			c.kinds[j] = ""
			if h != "" && !countSheetOnly[sheetimport.NormalizeHeader(h)] {
				c.unused = append(c.unused, cutTo(h))
			}
		}
		return c, true, nil
	}
	return c, false, nil
}

func cutTo(s string) string {
	s, _ = cutRunes(strings.TrimSpace(cellBreaks.Replace(s)), maxCountText)
	return s
}

// countMatch is what a code or name leads to.
type countMatch struct{ product, pack int } // product is an index

// countIndex finds products by what a file may call them. SKUs and barcodes
// are kept apart: one product's SKU can be another one's barcode.
type countIndex struct {
	products []domain.CountProduct
	skus     map[string][]countMatch // in lower case
	codes    map[string][]countMatch // barcodes, in lower case
	barcodes map[string][]countMatch // of 8 to 14 digits, by numberKey: without the zeros a spreadsheet drops
	digits   map[string][]countMatch // the same for a number of any length, to doubt a match
	zeros    map[string][]int        // SKUs by numberKey
	names    map[string][]int
}

func indexCountProducts(products []domain.CountProduct) countIndex {
	x := countIndex{products: products, skus: map[string][]countMatch{}, codes: map[string][]countMatch{}, barcodes: map[string][]countMatch{}, digits: map[string][]countMatch{}, zeros: map[string][]int{}, names: map[string][]int{}}
	put := func(to map[string][]countMatch, k string, m countMatch) {
		if !slices.Contains(to[k], m) {
			to[k] = append(to[k], m)
		}
	}
	for i, p := range products {
		if p.SKU != "" {
			put(x.skus, strings.ToLower(p.SKU), countMatch{i, 0})
			x.zeros[numberKey(p.SKU)] = append(x.zeros[numberKey(p.SKU)], i)
		}
		for _, c := range p.Codes {
			m, exact := countMatch{i, c.PackID}, x.codes
			if c.SKU {
				exact = x.skus
			}
			put(exact, strings.ToLower(c.Code), m)
			if allDigits(c.Code) {
				put(x.digits, numberKey(c.Code), m)
				if len(c.Code) >= 8 && len(c.Code) <= 14 {
					put(x.barcodes, numberKey(c.Code), m)
				}
			}
		}
		x.names[nameKey(p.Name)] = append(x.names[nameKey(p.Name)], i)
	}
	return x
}

// either says that a code could mean more than one thing.
func (x countIndex) either(c string, ms []countMatch) string {
	for _, m := range ms[1:] {
		if m.product != ms[0].product {
			return fmt.Sprintf("%s could be %s or %s. Write it in full under a column named SKU or Barcode.", cutTo(c), x.products[ms[0].product].Name, x.products[m.product].Name)
		}
	}
	return fmt.Sprintf("%s could be a single unit or a pack of %s. Put it under a column named SKU or Barcode.", cutTo(c), x.products[ms[0].product].Name)
}

// shortened is a number Excel shows, and saves to CSV, with digits missing.
var shortened = regexp.MustCompile(`^\d(?:[.,]\d+)?[eE]\+?\d+$`)

// code looks one code up as what its column says it is: "barcode", "sku", or
// "code" for either. As the other kind it is used only when nothing else could
// be meant. ok is false when it isn't known, and why says it can't be told.
func (x countIndex) code(kind, c, name string) (m countMatch, ok bool, why string) {
	key := strings.ToLower(c)
	hits, isSKU := x.skus[key], true
	switch {
	case kind == "code":
		for _, b := range x.codes[key] {
			if !slices.Contains(hits, b) {
				hits = append(slices.Clone(hits), b)
			}
		}
	case kind == "barcode" && len(x.codes[key]) > 0:
		hits, isSKU = x.codes[key], false
	case kind == "sku" && len(hits) > 0:
	default:
		if kind == "sku" {
			hits, isSKU = x.codes[key], false
		}
		if len(hits) == 0 {
			break
		}
		// The other kind. A code of the column's own kind that differs only
		// by zeros in front may be the one meant.
		all := slices.Clone(hits)
		if kind == "barcode" {
			all = append(all, x.digits[numberKey(c)]...)
		} else if allDigits(c) {
			for _, i := range x.zeros[numberKey(c)] {
				all = append(all, countMatch{i, 0})
			}
		}
		if slices.ContainsFunc(all, func(o countMatch) bool { return o != hits[0] }) {
			return m, false, x.either(c, all)
		}
	}
	if len(hits) > 1 {
		return m, false, x.either(c, hits)
	}
	if len(hits) == 1 {
		m = hits[0]
		// In a column for either, a barcode that lost its zeros can look
		// like a SKU.
		if kind == "code" && allDigits(c) {
			for _, b := range x.digits[numberKey(c)] {
				if b != m {
					return m, false, x.either(c, []countMatch{m, b})
				}
			}
			// And a SKU that lost them like a barcode. Two SKUs that differ
			// only by zeros are told apart by name, below.
			if near := x.zeros[numberKey(c)]; m.pack != 0 || !slices.Contains(near, m.product) {
				for _, i := range near {
					if o := (countMatch{i, 0}); o != m {
						return m, false, x.either(c, []countMatch{o, m})
					}
				}
			}
		}
		// A spreadsheet turns 00123 into 123, which may be another
		// product's SKU: then only the name can tell them apart.
		if near := x.zeros[numberKey(c)]; isSKU && allDigits(c) && len(near) > 1 && slices.Contains(near, m.product) {
			named := slices.DeleteFunc(slices.Clone(near), func(i int) bool { return nameKey(x.products[i].Name) != nameKey(name) })
			if len(named) != 1 {
				return m, false, fmt.Sprintf("SKUs %s and %s differ only by zeros in front. Add the product's name as it is in AumKeeper.", x.products[near[0]].SKU, x.products[near[1]].SKU)
			}
			m = countMatch{named[0], 0}
		}
		return m, true, ""
	}
	if shortened.MatchString(c) {
		return m, false, ""
	}
	near, bySKU := x.digits[numberKey(c)], x.zeros[numberKey(c)]
	if !allDigits(c) {
		near, bySKU = nil, nil
	}
	if len(near) > 1 {
		if near[0].product == near[1].product {
			return m, false, x.either(c, near)
		}
		return m, false, "Two products have this barcode with more and fewer zeros in front. Use the SKU."
	}
	if len(near) == 1 {
		if kind != "barcode" {
			for _, i := range bySKU {
				if (countMatch{i, 0}) != near[0] {
					return m, false, x.either(c, []countMatch{near[0], {i, 0}})
				}
			}
		}
		if len(x.barcodes[numberKey(c)]) == 0 { // too short to be sure of
			return m, false, fmt.Sprintf("Only the zeros in front differ from a code of %s. Write the code in full.", x.products[near[0].product].Name)
		}
		return near[0], true, ""
	}
	if len(bySKU) == 1 {
		p := x.products[bySKU[0]]
		if nameKey(p.Name) == nameKey(name) {
			return countMatch{bySKU[0], 0}, true, ""
		}
		return m, false, fmt.Sprintf("Only the zeros in front differ from SKU %s, %s. Write the SKU in full.", p.SKU, p.Name)
	}
	return m, false, ""
}

// find looks a line's product up by its codes and then its name. why is what
// to tell the owner when it can't be known, and byName reports that its code
// is not in AumKeeper.
func (x countIndex) find(barcode, sku, code, name string) (m countMatch, byName bool, why string, unknown bool) {
	var found []countMatch
	cut, missing := "", ""
	for _, c := range [][2]string{{"barcode", barcode}, {"sku", sku}, {"code", code}} {
		if c[1] == "" {
			continue
		}
		hit, ok, why := x.code(c[0], c[1], name)
		switch {
		case why != "":
			return m, false, why, false
		case ok:
			found = append(found, hit)
		case shortened.MatchString(c[1]):
			cut = c[1]
		default:
			missing = c[1]
		}
	}
	if len(found) > 0 {
		m = found[0]
		for _, f := range found[1:] {
			if f.product != m.product {
				return m, false, fmt.Sprintf("Its codes belong to two products: %s and %s.", x.products[m.product].Name, x.products[f.product].Name), false
			}
			if m.pack == 0 {
				m.pack = f.pack
			} else if f.pack != 0 && f.pack != m.pack {
				return m, false, "Its codes belong to two different packs.", false
			}
		}
		return m, false, "", false
	}
	if name != "" {
		var active []int
		for _, i := range x.names[nameKey(name)] {
			if x.products[i].Active {
				active = append(active, i)
			}
		}
		switch len(active) {
		case 1:
			return countMatch{active[0], 0}, cut != "" || missing != "", "", false
		case 0:
			if hidden := x.names[nameKey(name)]; len(hidden) == 1 {
				return countMatch{hidden[0], 0}, false, "", false // the caller says it isn't active
			}
		default:
			return m, false, fmt.Sprintf("%d products have this name. Add the SKU or barcode.", len(active)), false
		}
	}
	switch {
	case cut != "":
		return m, false, "Excel shortened this barcode, so some digits are missing. Format the column as a number without decimals, or use the SKU.", false
	case barcode == "" && sku == "" && code == "" && name == "":
		return m, false, "No product on this line.", false
	}
	return m, false, "Not in your products.", true
}

// singleUnit are the ways to write a single unit.
var singleUnit = map[string]bool{"": true, "each": true, "ea": true, "unit": true, "units": true, "pc": true, "pcs": true, "piece": true, "pieces": true, "single": true, "singles": true, "item": true, "items": true}

// packWords are general names for packs, and the word in the pack's own name.
var packWords = map[string]string{"case": "case", "cases": "case", "cs": "case", "pack": "pack", "packs": "pack", "pk": "pack", "box": "box", "boxes": "box", "carton": "carton", "cartons": "carton", "ctn": "carton", "dozen": "dozen"}

func packList(p domain.CountProduct) string {
	if len(p.Packs) == 0 {
		return "It has no packs in AumKeeper: count single units, or add the pack to the product first."
	}
	var names []string
	for _, k := range p.Packs {
		names = append(names, fmt.Sprintf("%s (%d)", k.Name, k.Units))
	}
	return "Its packs are: " + strings.Join(names, ", ") + "."
}

// units is how many single units one of unit is for a product.
func countUnits(p domain.CountProduct, unit string) (n int, why string) {
	key := nameKey(unit)
	single := singleUnit[key] || key == nameKey(p.Unit)
	var hits []domain.CountPack
	for _, k := range p.Packs {
		if nameKey(k.Name) == key {
			return k.Units, ""
		}
		if w := packWords[key]; w != "" && strings.Contains(nameKey(k.Name), w) {
			hits = append(hits, k)
		}
	}
	switch {
	case single && len(hits) == 0:
		return 1, ""
	case !single && len(hits) == 1:
		return hits[0].Units, ""
	case len(hits) > 0:
		return 0, fmt.Sprintf("%q could be more than one thing for this product. %s", cutTo(unit), packList(p))
	}
	return 0, fmt.Sprintf("%q isn't a pack of this product. %s", cutTo(unit), packList(p))
}

// countNumber reads a whole number. A sign is for adjustments only.
func countNumber(v string, signed bool) (n int, why string) {
	t := strings.ReplaceAll(strings.TrimSpace(v), "−", "-")
	negative := false
	if len(t) > 2 && t[0] == '(' && t[len(t)-1] == ')' { // how accountants write a minus
		negative, t = true, strings.TrimSpace(t[1:len(t)-1])
		if strings.HasPrefix(t, "-") || strings.HasPrefix(t, "+") {
			return 0, "The number has to be a whole number."
		}
	}
	t, plus := strings.CutPrefix(t, "+")
	if t = ungroup(strings.TrimSpace(t)); plus && strings.HasPrefix(t, "-") { // "+-3" could be either
		return 0, "The number has to be a whole number."
	}
	if whole, zeros, ok := strings.Cut(t, "."); ok && whole != "" && strings.Trim(zeros, "0") == "" {
		t = whole
	}
	n, err := strconv.Atoi(t)
	if err != nil || strings.HasPrefix(t, "+") {
		return 0, "The number has to be a whole number."
	}
	if negative {
		n = -n
	}
	switch {
	case n < 0 && !signed:
		return 0, "A count can't be below 0. To take stock away, choose \"Changes to add or take away\"."
	case n > maxCounted || n < -maxCounted:
		return 0, "The number is too large."
	}
	return n, ""
}

// PlanCountFile matches a file's lines to products.
func PlanCountFile(sheets []sheetimport.Sheet, products []domain.CountProduct, o CountFileOptions) (CountFile, error) {
	out := CountFile{Numbers: map[int]int{}}
	signed := o.Kind == domain.CountAdjustment
	var cols countColumns
	var sheet sheetimport.Sheet
	var firstErr error
	found := false
	for _, s := range sheets {
		c, ok, err := readCountColumns(s, o.Kind)
		switch {
		case ok && !found:
			cols, sheet, found = c, s, true
			continue
		case err != nil && firstErr == nil:
			firstErr = err
		}
		if s.Name != "" {
			out.LeftOut.Unused = append(out.LeftOut.Unused, "sheet "+cutTo(s.Name))
		}
	}
	if !found {
		if firstErr != nil {
			return out, firstErr
		}
		return out, countFileError("The first row has to name the columns: Barcode, SKU or Product, and Counted. Download the count sheet for an example.")
	}
	out.LeftOut.Unused = append(out.LeftOut.Unused, cols.unused...)

	type counted struct {
		line, n int
		problem domain.CountProblem
	}
	x := indexCountProducts(products)
	lines := map[int][]counted{} // by product index
	var order []int
	byName, firstByName := 0, ""
	renamed, firstRenamed := 0, ""
	rows := sheet.Rows[cols.row+1:]
	if len(rows) > MaxCountRows {
		return out, countFileError("The file has more than 10,000 lines. Split it and count one part at a time.")
	}
	for _, row := range rows {
		if row.Hidden {
			out.LeftOut.Hidden++
			continue
		}
		if len(cols.kinds) > 1 && row.Joined >= len(cols.kinds)-1 && row.Joined > 0 {
			return out, countFileError("Line %d has a quotation mark that joins it to the next line. Remove it and choose the file again.", row.Line)
		}
		// In a CSV, a comma too many moves the numbers into the wrong column.
		if row.Width > 0 && len(row.Cells) > len(cols.kinds) {
			return out, countFileError("Line %d has more values than there are columns. If a name has a comma in it, put quotation marks around it, or choose the Excel file instead.", row.Line)
		}
		get := func(i int) string {
			if i < 0 || i >= len(row.Cells) {
				return ""
			}
			v := strings.TrimSpace(row.Cells[i])
			// Our own downloads put ' before a value Excel would run.
			if len(v) > 1 && v[0] == '\'' && strings.ContainsRune("=+-@", rune(v[1])) {
				v = v[1:]
			}
			return v
		}
		barcode, sku, code, name := get(cols.at("barcode")), get(cols.at("sku")), get(cols.at("code")), get(cols.at("name"))
		number, cases, loose := get(cols.number), "", ""
		if cols.number < 0 {
			cases, loose = get(cols.at("cases")), get(cols.at("loose"))
		}
		if slices.Contains([]string{barcode, sku, code, name, number, cases, loose}, sheetimport.NoFormulaValue) {
			return out, countFileError("Line %d has a formula without a saved result. Open the file in Excel, save it and choose it again.", row.Line)
		}
		if barcode+sku+code+name+number+cases+loose == "" {
			continue
		}
		shown := number
		if cols.number < 0 {
			shown = strings.TrimSpace(cases + " cases " + loose)
			if cases+loose == "" {
				shown = ""
			}
		}
		if shown == "" {
			out.LeftOut.Blank++ // not counted, which is not zero
			continue
		}
		problem := domain.CountProblem{Line: row.Line, Code: cutTo(firstOf(sku, barcode, code)), Name: cutTo(name), Number: cutTo(shown)}
		leave := func(why string) {
			problem.Why = why
			out.LeftOut.Rows = append(out.LeftOut.Rows, problem)
		}
		m, named, why, unknown := x.find(barcode, sku, code, name)
		if why != "" {
			if unknown {
				out.LeftOut.Unknown++
			}
			leave(why)
			continue
		}
		p := products[m.product]
		if problem.Name == "" {
			problem.Name = p.Name
		}
		if !p.Active {
			leave("This product isn't active. Make it active first.")
			continue
		}
		if p.MadeToOrder {
			leave("This product is made to order, so AumKeeper keeps no stock of it.")
			continue
		}
		var pack *domain.CountPack // the one the code is for
		if m.pack != 0 {
			k := slices.IndexFunc(p.Packs, func(k domain.CountPack) bool { return k.ID == m.pack })
			if k < 0 {
				leave("This code is for a pack that is no longer used. Use the product's own code.")
				continue
			}
			pack = &p.Packs[k]
		}

		n := 0
		if cols.number >= 0 {
			if n, why = countNumber(number, signed); why != "" {
				leave(why)
				continue
			}
			per, unit := 1, get(cols.at("unit"))
			if unit != "" {
				if per, why = countUnits(p, unit); why != "" {
					leave(why)
					continue
				}
			}
			if cols.loose && (pack != nil || per != 1) {
				what := unit
				if pack != nil {
					what = pack.Name
				}
				leave(fmt.Sprintf("The line is for %s, but the column counts loose units. Use the product's own code, or name the column \"Counted\".", cutTo(what)))
				continue
			}
			if pack != nil {
				if unit != "" && per != pack.Units {
					leave(fmt.Sprintf("The code is for %s, but the line says %q.", pack.Name, cutTo(unit)))
					continue
				}
				per = pack.Units
			}
			n *= per
		} else {
			if cols.at("loose") >= 0 && (cases == "" || loose == "") {
				leave("Write 0 if there are no full cases or no loose units. A blank could mean it wasn't counted.")
				continue
			}
			full, why := countNumber(cases, signed)
			if why == "" && loose != "" {
				n, why = countNumber(loose, signed)
			}
			per := 1
			switch {
			case why != "":
			case pack != nil && strings.Contains(nameKey(pack.Name), "case"):
				per = pack.Units // the code says which case
			case pack != nil:
				why = fmt.Sprintf("The code is for %s, but the line counts cases. Use the product's own code, or the code of the case.", pack.Name)
			case full != 0:
				per, why = countUnits(p, "case")
			}
			if why != "" {
				leave(why)
				continue
			}
			n += full * per
		}
		if n > maxCounted || n < -maxCounted {
			leave("The number is too large.")
			continue
		}
		if name != "" && !named && nameKey(name) != nameKey(p.Name) {
			if renamed++; firstRenamed == "" {
				firstRenamed = fmt.Sprintf("line %d, %s, counted as %s", row.Line, cutTo(name), p.Name)
			}
		}
		if named {
			if byName++; firstByName == "" {
				firstByName = p.Name
			}
		}
		if lines[m.product] == nil {
			order = append(order, m.product)
		}
		lines[m.product] = append(lines[m.product], counted{line: row.Line, n: n, problem: problem})
	}

	added, same := 0, 0
	for _, i := range order {
		p, ls := products[i], lines[i]
		if len(ls) > 1 && !o.AddRepeats {
			var at []string
			for _, l := range ls {
				at = append(at, strconv.Itoa(l.line))
			}
			for _, l := range ls {
				l.problem.Why = fmt.Sprintf("The same product is on %s. Keep one, or choose to add repeated products together.", lineList(at))
				out.LeftOut.Rows = append(out.LeftOut.Rows, l.problem)
			}
			continue
		}
		total := 0
		for _, l := range ls {
			total += l.n
		}
		if len(ls) > 1 {
			added++
		}
		why := ""
		switch {
		case total > maxCounted || total < -maxCounted:
			why = "The number is too large."
		case !signed:
		case p.NotCounted:
			why = "Nobody has counted this product yet, so there is nothing to add to. Count it first."
		case p.Stock+total < 0:
			why = fmt.Sprintf("Only %d in stock, so this would go below 0.", p.Stock)
		}
		if why != "" {
			for _, l := range ls {
				l.problem.Why = why
				out.LeftOut.Rows = append(out.LeftOut.Rows, l.problem)
			}
			continue
		}
		if signed && total == 0 {
			same++
			continue
		}
		out.Numbers[p.ID] = total
	}
	slices.SortStableFunc(out.LeftOut.Rows, func(a, b domain.CountProblem) int { return a.Line - b.Line })
	if byName > 0 {
		out.LeftOut.Notes = append(out.LeftOut.Notes, fmt.Sprintf("%d %s matched by name, because the code in the file isn't in AumKeeper, such as %s.", byName, plural(byName, "product was", "products were"), firstByName))
	}
	if renamed > 0 {
		out.LeftOut.Notes = append(out.LeftOut.Notes, fmt.Sprintf("%d %s a different name in the file than in AumKeeper. The code was used. Check %s.", renamed, plural(renamed, "product has", "products have"), firstRenamed))
	}
	if added > 0 {
		out.LeftOut.Notes = append(out.LeftOut.Notes, fmt.Sprintf("%d %s on several lines, which were added together.", added, plural(added, "product was", "products were")))
	}
	if same > 0 {
		out.LeftOut.Notes = append(out.LeftOut.Notes, fmt.Sprintf("%d %s 0, so nothing changes there.", same, plural(same, "product adds up to", "products add up to")))
	}
	return out, nil
}

func firstOf(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
