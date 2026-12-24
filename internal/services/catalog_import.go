package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Limits for a catalog import: a spreadsheet of a few hundred products.
const (
	MaxImportBytes = 1 << 20
	MaxImportRows  = 500
	// MaxImportAmount is the largest price or cost the database keeps
	// (NUMERIC(12,2)); MaxImportStock the largest opening stock (#1285).
	MaxImportAmount = 9999999999.99
	MaxImportStock  = 1000000000
	// MaxImportDescription is the longest product description kept, in
	// characters: the same as the online store's own description. Shopify
	// copies a product's description onto every variant row, so without a
	// cap a 1 MB file could write hundreds of megabytes.
	MaxImportDescription = 2000
	// maxImportShort is more than any one-line product field may hold, so a
	// cell cut to it is still refused as too long.
	maxImportShort = 300
)

// Outcomes of one spreadsheet row.
const (
	ImportCreate = "create" // will be added
	ImportSkip   = "skip"   // already in the catalog, or repeats an earlier row
	ImportError  = "error"  // not valid; fix the row and preview again
	ImportUpdate = "update" // changes a product that is already in the catalog
	ImportFailed = "failed" // refused when saving (for example, a code taken in the meantime)
)

// ImportRow is one product row and what an import would do with it.
type ImportRow struct {
	Line    int
	Name    string
	SKU     string
	Outcome string
	Reason  string
	product *domain.Product // as read, for ImportCreate and ImportError
	// Change is what an ImportUpdate row changes. Name and SKU are then the
	// product's own, and Theirs is the file's name for it if that differs.
	Change *domain.ImportChange
	Theirs string
	// Unlike: the two names have no word in common.
	Unlike   bool
	Archived bool
}

// Product is the product an ImportCreate row would add.
func (r ImportRow) Product() domain.Product { return *r.product }

// ImportPreview is what an import of a spreadsheet would do. Nothing is
// saved until CommitImport runs.
type ImportPreview struct {
	// Source names a recognised vendor export file, such as "Shopify
	// product export file"; empty for AumKeeper's own columns.
	Source  string
	Ignored []string // columns in the file that are not used
	Notes   []string // how the file was read
	Rows    []ImportRow
	Create  int
	Skip    int
	Errors  int
	Update  int // products already in the catalog that change
	Matched int // rows that are one product already in the catalog
}

// ImportResult counts what a commit did.
type ImportResult struct {
	Created, Skipped, Failed int
}

// importColumns maps each recognised header (lower case) to a field.
var importColumns = map[string]string{
	"family": "family", "variant": "variant", "brand": "brand", "category": "category", "unit": "unit", "manufacturer": "manufacturer", "part number": "part", "specifications": "specifications", "description": "description",
	"name": "name", "product name": "name", "product": "name",
	"sku":     "sku",
	"barcode": "barcode", "upc": "barcode", "ean": "barcode",
	"price": "price", "selling price": "price", "retail price": "price",
	"cost": "cost", "unit cost": "cost",
	"stock": "stock", "opening stock": "stock", "quantity": "stock", "qty": "stock",
}

// ErrImportFile means the whole file cannot be imported; the message says why.
var ErrImportFile = errors.New("import file")

// importTable is an import file read into AumKeeper's own columns. A
// vendor's export file (#1104) is converted into the same columns, so every
// file goes through one preview and one de-duplication.
type importTable struct {
	body  [][]string
	lines []int // spreadsheet row of each body row (the header is row 1)
	cols  map[string]int
	// source names a recognised vendor export file; empty for AumKeeper's
	// own columns.
	source  string
	ignored []string // header names that are not used
	notes   []string // how the file was read, in plain words
	// byName: a row with no SKU, barcode or family is taken to be the
	// product that already has its name.
	byName bool
	// nameless: no column has a name, so the file can only change products
	// that are already in the catalog.
	nameless bool
	// update names the figures to change on products that are already in the
	// catalog: "price", "cost" and "stock". Empty leaves them alone.
	update  map[string]bool
	skipped map[int]string // body rows that aren't products, with the reason
	marks   []string       // currencies named beside amounts, upper case
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// ParseImportFile reads a spreadsheet exported as CSV. The first row names
// the columns; only name is required.
func ParseImportFile(src []byte) ([][]string, map[string]int, error) {
	t, err := parseImportTable(src)
	if err != nil {
		return nil, nil, err
	}
	return t.body, t.cols, nil
}

func parseImportTable(src []byte) (importTable, error) {
	if len(src) > MaxImportBytes {
		return importTable{}, fmt.Errorf("%w: the file is larger than 1 MB", ErrImportFile)
	}
	src = bytes.TrimPrefix(src, utf8BOM)
	r := csv.NewReader(bytes.NewReader(src))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	records, err := r.ReadAll()
	if err != nil {
		return importTable{}, fmt.Errorf("%w: it could not be read as CSV (%v)", ErrImportFile, err)
	}
	if len(records) == 0 {
		return importTable{}, fmt.Errorf("%w: the file is empty", ErrImportFile)
	}
	t, ok := vendorTable(records)
	if !ok {
		t = importTable{cols: map[string]int{}}
		for i, h := range records[0] {
			name := strings.TrimSpace(h)
			field, known := importColumns[strings.ToLower(name)]
			if _, dup := t.cols[field]; known && !dup {
				t.cols[field] = i
			} else if name != "" {
				t.ignored = append(t.ignored, name)
			}
		}
		if _, ok := t.cols["name"]; !ok {
			return importTable{}, fmt.Errorf("%w: the first row needs a column named name or product name", ErrImportFile)
		}
		t.body = records[1:]
		for i := range t.body {
			t.lines = append(t.lines, i+2)
		}
	}
	if len(t.body) > MaxImportRows {
		return importTable{}, fmt.Errorf("%w: import up to %d products at a time", ErrImportFile, MaxImportRows)
	}
	return t, nil
}

// PlanImport checks each row against validation and the workspace's current
// catalog. It changes nothing.
func (s *ProductService) PlanImport(ctx context.Context, workspaceID int, src []byte) (ImportPreview, error) {
	if workspaceID <= 0 {
		return ImportPreview{}, ErrNoWorkspace
	}
	t, err := parseImportTable(src)
	if err != nil {
		return ImportPreview{}, err
	}
	return s.planTable(ctx, workspaceID, t)
}

// planTable is PlanImport for a file already read into AumKeeper's columns.
func (s *ProductService) planTable(ctx context.Context, workspaceID int, t importTable) (ImportPreview, error) {
	body, cols := t.body, t.cols
	existing, existingCodes, err := s.repo.CatalogCodes(ctx, workspaceID)
	if err != nil {
		return ImportPreview{}, err
	}
	variants := map[[2]string]bool{}
	variantKey := func(family, variant string) [2]string {
		return [2]string{strings.ToLower(family), strings.ToLower(variant)}
	}
	named := make(map[string]bool, len(existing)) // names in the catalog and earlier in the file
	skuOwner := make(map[string]string, len(existing))
	codeOwner := make(map[string]string, len(existingCodes))
	at := make(map[int]int, len(existing))                         // place in existing by ID
	idOf := make(map[string]int, len(existing)+len(existingCodes)) // by SKU or barcode
	packOf := map[string]string{}                                  // codes of a case or other pack
	product := func(id int) repository.CatalogEntry { return existing[at[id]] }
	for n, p := range existing {
		at[p.ID] = n
		sku := strings.ToLower(p.SKU)
		idOf[sku], skuOwner[sku] = p.ID, p.Name
		if p.Family != "" {
			variants[variantKey(p.Family, p.Variant)] = true
		}
		named[strings.ToLower(p.Name)] = true
	}
	for _, c := range existingCodes {
		n, ok := at[c.ProductID]
		if !ok {
			continue // added since the products were read
		}
		code, name := strings.ToLower(c.Code), existing[n].Name
		codeOwner[code] = name
		if c.Pack != "" {
			packOf[code], skuOwner[code] = c.Pack+" of "+name, name
		} else {
			idOf[code] = c.ProductID
		}
	}
	seenSKU := map[string]bool{}
	seenCode := map[string]bool{}
	changed := map[int]bool{} // products an earlier row changes
	zeros := 0

	out := ImportPreview{Source: t.source, Ignored: t.ignored, Notes: t.notes, Rows: make([]ImportRow, 0, len(body))}
	cutDescriptions := 0
	shortened := map[string]string{} // over-long cells, by what the file said
	for i, rec := range body {
		row := ImportRow{Line: t.lines[i]}
		cell := func(field string) string {
			if c, ok := cols[field]; ok && c < len(rec) {
				return strings.TrimSpace(rec[c])
			}
			return ""
		}
		// short is a cell that must fit in a short field. A longer one is
		// refused below, so only its start is kept: every variant row of a
		// vendor file repeats its product's title (#1388).
		short := func(field string) string {
			v := cell(field)
			if len(v) <= maxImportShort {
				return v
			}
			if _, ok := shortened[v]; !ok {
				cut, _ := cutRunes(strings.Join(strings.Fields(v), " "), maxImportShort)
				shortened[v] = strings.Clone(cut)
			}
			return shortened[v]
		}
		row.Name, row.SKU = short("name"), short("sku")
		var codes []string
		if b := cell("barcode"); b != "" {
			codes = append(codes, b)
		}
		// A vendor file may give several barcodes, one per line.
		for _, b := range strings.Split(cell("barcodes"), "\n") {
			if b = strings.TrimSpace(b); b != "" {
				codes = append(codes, b)
			}
		}
		p := domain.Product{
			WorkspaceID: workspaceID, Name: row.Name, SKU: row.SKU, Brand: short("brand"), Category: short("category"), Description: cell("description"), Unit: cell("unit"), Status: domain.ProductStatusActive,
		}
		if cut, ok := cutRunes(p.Description, MaxImportDescription); ok {
			p.Description = strings.TrimSpace(cut)
			cutDescriptions++
		}
		if st := cell("status"); st != "" {
			p.Status = st
		}
		p.Family, p.Variant, p.Manufacturer, p.PartNumber = short("family"), short("variant"), short("manufacturer"), short("part")
		if p.Variant != "" {
			row.Name += " · " + p.Variant
		}
		attrs, attrErr := domain.ParseAttributes(cell("specifications"))
		p.Attributes = attrs
		p.Barcodes = codes
		var parseErr string
		p.Price, parseErr = importMoney(cell("price"), "Price")
		if parseErr == "" {
			p.Cost, parseErr = importMoney(cell("cost"), "Cost")
		}
		if parseErr == "" {
			if v := cell("stock"); v != "" {
				n, err := strconv.Atoi(ungroup(v))
				switch {
				case err != nil || n < 0:
					parseErr = "Opening stock must be a whole number, zero or more."
				case n > MaxImportStock:
					// Stock is a 32-bit column; a larger figure is a typo (#1285).
					parseErr = "Opening stock is too large. Check the number."
				}
				p.StockQuantity = n
			}
		}

		if parseErr == "" && t.byName && shortenedCode.MatchString(row.SKU) {
			parseErr = "The spreadsheet shortened this SKU, so its last digits are lost. Format the column as a number with no decimals, save the file and upload it again."
		}
		if parseErr == "" && slices.ContainsFunc(codes, shortenedCode.MatchString) {
			parseErr = "The spreadsheet shortened this barcode, so its last digits are lost. Format the column as a number with no decimals, save the file and upload it again."
		}

		// The products that the row's codes belong to: one is a match.
		var owners []int
		pack := ""
		for _, c := range append([]string{row.SKU}, codes...) {
			if pack == "" && c != "" {
				pack = packOf[strings.ToLower(c)]
			}
			if id := idOf[strings.ToLower(c)]; c != "" && id != 0 && !slices.Contains(owners, id) {
				owners = append(owners, id)
			}
		}
		if len(owners) == 1 && pack == "" && t.skipped[i] == "" {
			out.Matched++
		}

		switch {
		case t.skipped[i] != "":
			row.Outcome, row.Reason = ImportSkip, t.skipped[i]
		case attrErr != nil:
			row.Outcome, row.Reason = ImportError, attrErr.Error()
		case parseErr != "":
			row.Outcome, row.Reason = ImportError, parseErr
		case pack != "" && (len(t.update) > 0 || t.nameless):
			// Its price and count are those of the whole pack.
			row.Outcome, row.Reason = ImportError, "This is the code of "+pack+", not of a single one. Nothing is changed."
		case t.nameless && len(owners) == 0:
			row.Outcome, row.Reason = ImportError, "No product in your catalog has this code."
		case t.nameless && len(t.update) == 0 && len(owners) == 1:
			row.Name = product(owners[0]).Name
			row.Outcome, row.Reason = ImportSkip, "Choose above what to update."
		case len(t.update) > 0 && len(owners) > 1:
			row.Outcome, row.Reason = ImportError, "Its codes belong to different products: "+product(owners[0]).Name+" and "+product(owners[1]).Name+". Neither is changed."
		case len(t.update) > 0 && len(owners) == 1:
			old := product(owners[0])
			// What changes is named as in the catalog: a list from someone
			// else may use the same item number for something different.
			theirs := row.Name
			row.Name, row.SKU, row.Archived = old.Name, old.SKU, old.Status == domain.ProductStatusArchived
			if old.Variant != "" {
				row.Name += " · " + old.Variant
			}
			if a, b := nameWords(theirs), nameWords(row.Name); theirs != "" && !slices.Equal(a, b) {
				row.Theirs = theirs
				row.Unlike = !slices.ContainsFunc(a, func(w string) bool { return !sizeWord.MatchString(w) && slices.Contains(b, w) })
			}
			change := domain.ImportChange{ProductID: old.ID}
			money := func(field string, was, now float64) *[2]int64 {
				a, b := domain.Cents(was), domain.Cents(now)
				if !t.update[field] || cell(field) == "" || a == b {
					return nil
				}
				if b == 0 { // far more often a missing figure than a free product
					zeros++
					return nil
				}
				return &[2]int64{a, b}
			}
			change.Price, change.Cost = money("price", old.Price, p.Price), money("cost", old.Cost, p.Cost)
			if t.update["stock"] && cell("stock") != "" && old.Stock != p.StockQuantity {
				change.Stock = &[2]int64{int64(old.Stock), int64(p.StockQuantity)}
			}
			switch {
			case changed[old.ID]:
				row.Outcome, row.Reason = ImportSkip, "Repeats an earlier row in this file."
			case change.Price == nil && change.Cost == nil && change.Stock == nil:
				row.Outcome, row.Reason = ImportSkip, "Already up to date."
			default:
				row.Outcome, row.Change = ImportUpdate, &change
			}
			changed[old.ID] = true
		default:
			normalizeProduct(&p)
			if errs := validateProduct(p); errs != nil {
				row.Outcome, row.Reason = ImportError, errs.Error()
				break
			}
			sku := strings.ToLower(p.SKU)
			var lower []string
			for _, c := range codes {
				lower = append(lower, strings.ToLower(c))
			}
			seenInFile, owner := false, ""
			for _, c := range lower {
				seenInFile = seenInFile || seenCode[c]
				if owner == "" {
					owner = codeOwner[c]
				}
			}
			switch {
			case p.Family != "" && variants[variantKey(p.Family, p.Variant)]:
				row.Outcome, row.Reason = ImportSkip, "This family already has that variant."
			case sku != "" && seenSKU[sku]:
				row.Outcome, row.Reason = ImportSkip, "Repeats an earlier row in this file."
			case seenInFile:
				row.Outcome, row.Reason = ImportSkip, "Barcode repeats an earlier row in this file."
			case sku != "" && skuOwner[sku] != "":
				row.Outcome, row.Reason = ImportSkip, "SKU is already used by "+skuOwner[sku]+". Existing products are not changed."
			case owner != "":
				row.Outcome, row.Reason = ImportSkip, "Barcode is already used by "+owner+". Existing products are not changed."
			case t.byName && sku == "" && len(codes) == 0 && p.Family == "" && named[strings.ToLower(p.Name)]:
				// With no SKU or barcode the name is all there is to go by.
				// Without this, uploading the same file again adds every
				// such product again (#627).
				row.Outcome, row.Reason = ImportSkip, "A product with this name is already in your catalog or earlier in this file. Add a SKU or barcode if it is a different product."
			default:
				row.Outcome = ImportCreate
				named[strings.ToLower(p.Name)] = true
				if p.Family != "" {
					variants[variantKey(p.Family, p.Variant)] = true
				}
			}
			if sku != "" {
				seenSKU[sku] = true
			}
			for _, c := range lower {
				seenCode[c] = true
			}
		}
		if row.Outcome == ImportCreate || row.Outcome == ImportError {
			row.product = &p
		}
		switch row.Outcome {
		case ImportCreate:
			out.Create++
		case ImportUpdate:
			out.Update++
		case ImportSkip:
			out.Skip++
		case ImportError:
			out.Errors++
		}
		out.Rows = append(out.Rows, row)
	}
	if cutDescriptions > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s longer than 2,000 characters, so only the first 2,000 are kept.",
			cutDescriptions, plural(cutDescriptions, "description was", "descriptions were")))
	}
	if zeros > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s 0 in your file for a product that has one now. %s left as %s.", zeros,
			plural(zeros, "price or cost is", "prices or costs are"), plural(zeros, "It is", "They are"), plural(zeros, "it is", "they are")))
	}
	return out, nil
}

// sizeWord is a number, size or unit: two products that share only these are
// not alike.
var sizeWord = regexp.MustCompile(`^(?:\d+\pL{0,3}|oz|fl|ml|cl|l|lt|g|gr|kg|mg|lb|lbs|ct|pk|pack|pc|pcs|ea|each|gal|qt|pt|in|ft|cm|mm|m|x|s|xs|xl|xxl|of|the|and|with|size|small|medium|large)$`)

// nameWords are the words and numbers of a name, in lower case.
func nameWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) })
}

// CommitImport adds the rows the plan marks as creatable. It runs the same
// plan first, so a retry after a partial import skips what is already there.
func (s *ProductService) CommitImport(ctx context.Context, workspaceID int, src []byte, by domain.User) (ImportResult, error) {
	return s.CommitImportOnce(ctx, workspaceID, src, by, "")
}

// CommitImportOnce is CommitImport for a submitted form. key stands for
// that form and this file, and each row gets its own key from it, so a
// repeat, even at the same time, adds each row once and finishes an import
// that was cut off. A row the form already added counts as created. "" means
// no repeat check.
func (s *ProductService) CommitImportOnce(ctx context.Context, workspaceID int, src []byte, by domain.User, key string) (ImportResult, error) {
	plan, err := s.PlanImport(ctx, workspaceID, src)
	if err != nil {
		return ImportResult{}, err
	}
	made := map[string]int{}
	if key != "" {
		keys := make([]string, len(plan.Rows))
		for i := range plan.Rows {
			keys[i] = key + "-" + strconv.Itoa(i)
			if p := plan.Rows[i].product; p != nil {
				p.RequestKey = keys[i]
			}
		}
		// Read after the plan: a row the plan skips because a repeat of
		// this form just added it is then found here.
		if made, err = s.repo.ByRequestKeys(ctx, workspaceID, keys); err != nil {
			return ImportResult{}, err
		}
	}
	var res ImportResult
	for i, row := range plan.Rows {
		if _, ok := made[key+"-"+strconv.Itoa(i)]; ok {
			res.Created++
			continue
		}
		switch row.Outcome {
		case ImportSkip:
			res.Skipped++
		case ImportError:
			res.Failed++
		case ImportCreate:
			if _, err := s.CreateProductAs(ctx, *row.product, by); err != nil {
				var taken *CodeTakenError
				if errors.As(err, &taken) {
					res.Skipped++ // taken since the preview; leave it alone
					continue
				}
				res.Failed++
				continue
			}
			res.Created++
		}
	}
	return res, nil
}

// grouped is a number with commas between its thousands. "0,125" is not.
var grouped = regexp.MustCompile(`^-?[1-9]\d{0,2}(?:,\d{3})+(?:\.\d+)?$`)

// ungroup takes the commas out of a grouped number. Any other comma stays,
// so that "12,00" is refused and not read as 1200 (#627).
func ungroup(v string) string {
	if grouped.MatchString(v) {
		return strings.ReplaceAll(v, ",", "")
	}
	return v
}

// importMoney reads a price or cost such as "12.50" or "$1,250".
func importMoney(v, label string) (float64, string) {
	if v == "" {
		return 0, ""
	}
	f, err := strconv.ParseFloat(ungroup(strings.TrimSpace(strings.TrimPrefix(v, "$"))), 64)
	// ParseFloat also reads "NaN" and "Inf"; neither is an amount (#1285).
	// Prices and costs are NUMERIC(12,2), so anything larger can't be saved.
	if err != nil || strings.ContainsAny(v, "eExX") || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, label + " must be an amount such as 12.50."
	}
	if f > MaxImportAmount {
		return 0, label + " is too large. Check the amount."
	}
	return f, ""
}

// cutRunes returns the first n characters of s, and whether it cut any.
func cutRunes(s string, n int) (string, bool) {
	i := 0
	for j := range s {
		if i == n {
			return s[:j], true
		}
		i++
	}
	return s, false
}
