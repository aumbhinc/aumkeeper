package services

import (
	"bytes"
	"cmp"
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

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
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
	product domain.Product
	// Change is what an ImportUpdate row changes. Name and SKU are then the
	// product's own, and Theirs is the file's name for it if that differs.
	Change *domain.ImportChange
	Theirs string
	// Unlike: the two names have no word in common.
	Unlike   bool
	Archived bool
	// Doubt says why the row looks unlike the rest of its file, or unlike
	// its product in the catalog: a comma too many and one too few can move
	// values into the wrong columns. It is not refused for this (#1420).
	Doubt string
}

// Product is the product the row would add.
func (r ImportRow) Product() domain.Product { return r.product }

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
	// Only: rows that match no product are skipped, not added.
	Only bool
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
	"made to order": "madetoorder", "made_to_order": "madetoorder", "made-to-order": "madetoorder",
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
	// update names the details to change on products that are already in the
	// catalog, from ImportUpdatable. Empty leaves them alone.
	update  map[string]bool
	only    *bool          // ImportMapping.Only
	menu    *bool          // ImportMapping.Menu
	skipped map[int]string // body rows that aren't products, with the reason
	// unsold are the rows skipped as no longer for sale, with what else is
	// wrong with them. A product found by its ID is updated all the same.
	unsold map[int]string
	// unsure is why no row is read until the owner chooses the price column.
	unsure string
	marks  []string // currencies named beside amounts, upper case
	// doubts says, by line of the file, why a row looks unlike the rest of
	// its file. It is pointed out, not refused (#1420).
	doubts map[int]string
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
	existing, err := s.ListProducts(ctx, workspaceID)
	if err != nil {
		return ImportPreview{}, err
	}
	variants := map[[2]string]bool{}
	variantKey := func(p domain.Product) [2]string {
		return [2]string{strings.ToLower(p.Family), strings.ToLower(p.Variant)}
	}
	named := map[string]bool{}   // names in the catalog and earlier in the file
	unsized := map[string]bool{} // those without a variant
	skuOwner := map[string]string{}
	// Numbers without the zeros in front, which spreadsheets drop.
	type numbered struct{ sku, name string }
	skuNumber := map[string]numbered{}
	label := func(p domain.Product) string { return strings.ToLower(p.Name + "\n" + p.Variant) }
	codeOwner := map[string]string{}
	byID, idsOf := map[int]domain.Product{}, map[string][]int{} // by SKU or barcode
	near, nearPack := map[string][]int{}, map[string]string{}   // by numberKey, only to doubt a match
	packOf := map[string]string{}                               // codes of a case or other pack
	nameOwner := map[string]int{}                               // by name, -1 for more than one
	for _, p := range existing {
		byID[p.ID] = p
		sku := strings.ToLower(p.SKU)
		idsOf[sku] = append(idsOf[sku], p.ID)
		for _, c := range append([]string{p.SKU}, p.Barcodes...) {
			near[numberKey(c)] = append(near[numberKey(c)], p.ID)
		}
		if p.Family != "" {
			variants[variantKey(p)] = true
		} else {
			unsized[strings.ToLower(p.Name)] = true
		}
		for _, pk := range p.Packs {
			for _, c := range append([]string{pk.SKU}, pk.Barcodes...) {
				if c != "" {
					nearPack[numberKey(c)] = pk.Name + " of " + p.Name
					packOf[strings.ToLower(c)], packOf[barcodeKey(c)] = pk.Name+" of "+p.Name, pk.Name+" of "+p.Name
					skuOwner[strings.ToLower(c)], codeOwner[barcodeKey(c)] = p.Name, p.Name
				}
			}
		}
		named[strings.ToLower(p.Name)] = true
		if k := strings.ToLower(p.Name); p.Variant == "" && nameOwner[k] == 0 {
			nameOwner[k] = p.ID
		} else {
			nameOwner[k] = -1 // two products: the name says neither
		}
		skuOwner[strings.ToLower(p.SKU)] = p.Name
		if allDigits(p.SKU) {
			skuNumber[strings.TrimLeft(p.SKU, "0")] = numbered{p.SKU, label(p)}
		}
		for _, b := range p.Barcodes {
			codeOwner[barcodeKey(b)] = p.Name
			// Two products can have one number with more and fewer zeros in
			// front: a row with it means neither for certain.
			for _, k := range []string{strings.ToLower(b), barcodeKey(b)} {
				idsOf[k] = append(idsOf[k], p.ID)
			}
		}
	}
	seenSKU := map[string]bool{}
	seenCode := map[string]bool{}
	seenAny := map[string]bool{} // SKUs and barcodes as written
	changed := map[int]bool{}    // products an earlier row changes
	free := 0                    // figures of 0 for products that have one

	at := func(rec []string, field string) string {
		if c, ok := cols[field]; ok && c < len(rec) {
			return strings.TrimSpace(rec[c])
		}
		return ""
	}
	// The product a row names by its ID in this catalog.
	withID := func(rec []string) (domain.Product, bool) {
		id, err := strconv.Atoi(at(rec, "id"))
		p, ok := byID[id]
		return p, err == nil && ok
	}
	only := false
	if t.only != nil {
		only = *t.only
	} else {
		only = slices.ContainsFunc(body, func(rec []string) bool {
			p, ok := withID(rec)
			return ok && (strings.EqualFold(at(rec, "sku"), p.SKU) || slices.Contains(idsOf[barcodeKey(at(rec, "barcode"))], p.ID))
		})
	}

	out := ImportPreview{Source: t.source, Ignored: t.ignored, Notes: t.notes, Only: only}
	// Rows whose price or cost is far from their product's in the catalog,
	// and how many could be compared (#1420).
	type far struct {
		row int
		why string
	}
	var farRows []far
	compared := 0
	cutDescriptions, dearer, dearest, zeros, zerosAt := 0, 0, "", 0, ""
	dishStock := 0                   // new dishes with a stock figure, which is left out
	unsold := map[string]int{}       // products added as a draft or archived
	shortened := map[string]string{} // over-long cells, by what the file said
	for i, rec := range body {
		if err := ctx.Err(); err != nil {
			return ImportPreview{}, err
		}
		row := ImportRow{Line: t.lines[i]}
		cell := func(field string) string { return at(rec, field) }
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
		cut, long := cutRunes(p.Description, MaxImportDescription)
		if long {
			p.Description = strings.TrimSpace(cut)
			cutDescriptions++
		}
		if st := cell("status"); st != "" {
			p.Status = st
		}
		p.MadeToOrder = cell("made to order") == "1" // a menu's (#1103)
		p.Family, p.Variant, p.Manufacturer, p.PartNumber = short("family"), short("variant"), short("manufacturer"), short("part")
		if p.Variant != "" {
			row.Name += " · " + p.Variant
		}
		attrs, attrErr := domain.ParseAttributes(cell("specifications"))
		p.Attributes = attrs
		p.Barcodes = codes
		var priceErr, costErr, stockErr, codeErr string
		dish, dishSaid, dishErr := t.madeToOrder(cell("madetoorder"))
		p.Price, priceErr = importMoneyIn(s.currency, cell("price"), "Price")
		p.Cost, costErr = importMoneyIn(s.currency, cell("cost"), "Cost")
		if v := cell("stock"); v != "" {
			n, err := strconv.Atoi(ungroup(v))
			switch {
			case err != nil || n < 0:
				stockErr = stockProblem(v)
			case n > MaxImportStock:
				// Stock is a 32-bit column; a larger figure is a typo (#1285).
				stockErr = "Opening stock is too large. Check the number."
			}
			p.StockQuantity = n
		}
		row.product = p

		if t.byName && shortenedCode.MatchString(row.SKU) {
			codeErr = "The spreadsheet shortened this SKU, so its last digits are lost. Format the column as a number with no decimals, save the file and upload it again."
		}
		if codeErr == "" && slices.ContainsFunc(codes, shortenedCode.MatchString) {
			codeErr = "The spreadsheet shortened this barcode, so its last digits are lost. Format the column as a number with no decimals, save the file and upload it again."
		}

		// The products that the row's codes belong to: one is a match.
		var owners []int
		pack := ""
		for _, c := range append([]string{row.SKU}, codes...) {
			if c == "" {
				continue
			}
			// As written, and without the zeros in front of a barcode.
			for _, k := range []string{strings.ToLower(c), barcodeKey(c)} {
				if pack == "" {
					pack = packOf[k]
				}
				for _, id := range idsOf[k] {
					if !slices.Contains(owners, id) {
						owners = append(owners, id)
					}
				}
			}
		}
		taken := slices.Clone(owners)
		// An ID of this catalog comes before the codes, but only with one that
		// agrees: rows get mixed up in a spreadsheet, and other lists have IDs
		// too.
		byItsID, foreign := false, ""
		unconfirmed := cell("id") != "" && row.SKU == "" && len(codes) == 0
		if p, ok := withID(rec); ok {
			coded, agrees, others := false, false, false
			for _, c := range append([]string{row.SKU}, codes...) {
				if c == "" || shortenedCode.MatchString(c) {
					continue
				}
				coded = true
				of := slices.Concat(idsOf[strings.ToLower(c)], idsOf[barcodeKey(c)])
				switch {
				case slices.Contains(of, p.ID), len(of) == 0 && slices.Contains(near[numberKey(c)], p.ID):
					agrees = true
				case len(of) > 0:
					others = true
				}
			}
			switch {
			case others:
				if !slices.Contains(owners, p.ID) {
					owners = append([]int{p.ID}, owners...)
				}
			case agrees:
				owners, byItsID = []int{p.ID}, true
			case coded:
				foreign = p.Name
			}
		}
		// Another product or pack whose number is the same but for zeros in
		// front, in any column and of any length, is too little to change
		// that one by, and enough to doubt the match.
		var doubt []int
		nearby := ""
		for _, c := range append([]string{row.SKU}, codes...) {
			if c == "" {
				continue
			}
			if nearby == "" {
				nearby = nearPack[numberKey(c)]
			}
			for _, id := range near[numberKey(c)] {
				if !slices.Contains(doubt, id) {
					doubt = append(doubt, id)
				}
			}
		}
		if !byItsID && (len(owners) > 0 || len(doubt) > 1) {
			for _, id := range doubt {
				if !slices.Contains(owners, id) {
					owners = append(owners, id)
				}
			}
			if pack == "" {
				pack = nearby
			}
		}
		skipped := t.skipped[i]
		if other, unsold := t.unsold[i]; unsold && byItsID {
			skipped = other
		}
		if len(owners) == 1 && pack == "" && skipped == t.unsure {
			out.Matched++
		}
		updating := len(owners) == 1 && (len(t.update) > 0 || byItsID)
		if dish && !updating {
			// A new dish keeps no stock (#1432): the file's figure is left out.
			stockErr, p.StockQuantity = "", 0
			p.MadeToOrder = true
			row.product = p
		}
		// What isn't used can't be wrong.
		switch {
		case only && len(owners) == 0:
			attrErr, priceErr, costErr, stockErr, dishErr = nil, "", "", "", ""
		case updating:
			attrErr = nil
			if !t.update["madetoorder"] {
				dishErr = ""
			}
			for f, problem := range map[string]*string{"price": &priceErr, "cost": &costErr, "stock": &stockErr} {
				if !t.update[f] {
					*problem = ""
				}
			}
			if byItsID {
				codeErr = ""
			}
		}
		parseErr := cmp.Or(priceErr, costErr, stockErr, codeErr, dishErr)

		switch {
		case skipped != "":
			row.Outcome, row.Reason = ImportSkip, skipped
		case unconfirmed:
			row.Outcome, row.Reason = ImportSkip, "This row has an ID but no SKU or barcode to confirm it. If it is a new product, set AumKeeper product ID to “Don't import” under More details."
		case attrErr != nil:
			row.Outcome, row.Reason = ImportError, attrErr.Error()
		case parseErr != "":
			row.Outcome, row.Reason = ImportError, parseErr
		case pack != "" && (len(t.update) > 0 || t.nameless):
			// Its price and count are those of the whole pack.
			row.Outcome, row.Reason = ImportError, "This is the code of "+pack+", not of a single one. Nothing is changed."
		case foreign != "" && len(t.update) > 0:
			row.Outcome, row.Reason = ImportError, "The ID in this row is that of "+foreign+", but the SKU or barcode is not. Nothing is changed."
		case t.nameless && !only && len(owners) == 0:
			row.Outcome, row.Reason = ImportError, "No product in your catalog has this code."
		case (t.nameless || byItsID || only) && len(t.update) == 0 && len(owners) == 1:
			row.Name = byID[owners[0]].Name
			row.Outcome, row.Reason = ImportSkip, "Choose above what to update."
		case len(t.update) > 0 && len(owners) > 1:
			row.Outcome, row.Reason = ImportError, "Its codes belong to different products: "+byID[owners[0]].Name+" and "+byID[owners[1]].Name+". Neither is changed."
		case len(t.update) > 0 && len(owners) == 1:
			old := byID[owners[0]]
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
					free++
					return nil
				}
				return &[2]int64{a, b}
			}
			change.Price, change.Cost = money("price", old.Price, p.Price), money("cost", old.Cost, p.Cost)
			// Whether it is made to order changes only when the owner ticks
			// it, and is listed like any other change (#1432).
			if t.update["madetoorder"] && dishSaid && dish != old.MadeToOrder {
				change.MadeToOrder = &[2]bool{old.MadeToOrder, dish}
			}
			// A made-to-order dish keeps no stock (#1158): its stock cell is
			// ignored. A dish that is stocked again counts from the file's
			// figure when the owner chose to update stock, or else from the
			// stock still on record, which the check then shows.
			stocked := change.MadeToOrder != nil && !change.MadeToOrder[1]
			counts := stocked || !old.MadeToOrder && change.MadeToOrder == nil
			if t.update["stock"] && cell("stock") != "" && counts && old.StockQuantity != p.StockQuantity {
				change.Stock = &[2]int64{int64(old.StockQuantity), int64(p.StockQuantity)}
			}
			if stocked && change.Stock == nil {
				kept := int64(old.StockQuantity)
				change.Counted = &kept
			}
			if change.MadeToOrder != nil && change.MadeToOrder[1] && change.Price == nil {
				// It sells at the price on record from now on, without a
				// stock limit, so the check shows it (#1432).
				priced := domain.Cents(old.Price)
				change.Priced = &priced
			}
			textErr := t.changeTexts(&change, old, p, cell("description"))
			if change.Name != nil && !row.Unlike {
				row.Theirs = "" // shown as the change
			}
			if long && change.Description == nil {
				cutDescriptions--
			}
			switch {
			case changed[old.ID]:
				row.Outcome, row.Reason = ImportSkip, "Repeats an earlier row in this file."
			case textErr != nil:
				row.Outcome, row.Reason = ImportError, textErr.Error()
			case change.Empty():
				row.Outcome, row.Reason = ImportSkip, "Already up to date."
			default:
				row.Outcome, row.Change = ImportUpdate, &change
			}
			changed[old.ID] = true
		case only:
			row.Outcome, row.Reason = ImportSkip, "No product in your catalog matches this row, so it is left out."
		default:
			normalizeProduct(&row.product)
			if errs := validateProduct(row.product); errs != nil {
				row.Outcome, row.Reason = ImportError, errs.Error()
				break
			}
			sku := strings.ToLower(row.product.SKU)
			var lower []string
			for _, c := range codes {
				lower = append(lower, barcodeKey(c))
			}
			seenInFile, owner := false, ""
			for _, c := range lower {
				seenInFile = seenInFile || seenCode[c]
				if owner == "" {
					owner = codeOwner[c]
				}
			}
			var alike numbered
			if t.byName && allDigits(sku) {
				alike = skuNumber[strings.TrimLeft(sku, "0")]
			}
			switch {
			case row.product.Family != "" && variants[variantKey(row.product)]:
				row.Outcome, row.Reason = ImportSkip, "“"+row.product.Family+"” in “"+row.product.Variant+"” is already in your catalog or earlier in this file. If this is a different product, give it another name in the file."
			case sku != "" && seenSKU[sku]:
				row.Outcome, row.Reason = ImportSkip, "Repeats an earlier row in this file."
			case seenInFile:
				row.Outcome, row.Reason = ImportSkip, "Barcode repeats an earlier row in this file."
			case sku != "" && skuOwner[sku] != "":
				row.Outcome, row.Reason = ImportSkip, "SKU is already used by "+skuOwner[sku]+". Existing products are not changed."
			case owner != "":
				row.Outcome, row.Reason = ImportSkip, "Barcode is already used by "+owner+". Existing products are not changed."
			// One code is one product's, whichever column it stands in.
			case len(taken) > 0:
				row.Outcome, row.Reason = ImportSkip, "Its code is already used by "+byID[taken[0]].Name+". Existing products are not changed."
			case sku != "" && packOf[barcodeKey(sku)] != "":
				row.Outcome, row.Reason = ImportSkip, "Its code is already used by "+packOf[barcodeKey(sku)]+". Existing products are not changed."
			case slices.ContainsFunc(append([]string{sku}, codes...), func(c string) bool { return c != "" && seenAny[strings.ToLower(c)] }):
				row.Outcome, row.Reason = ImportSkip, "Its code repeats an earlier row in this file."
			// A menu read from a page or photos adds an unpriced dish as a
			// draft instead (#1103): only a product file's dishes need one.
			case dish && row.product.Price <= 0:
				row.Outcome, row.Reason = ImportError, "A dish made to order sells as soon as it is added, so it needs its price in your file."
			case alike.sku != "" && !strings.EqualFold(alike.sku, sku) && alike.name == label(row.product):
				row.Outcome, row.Reason = ImportSkip, "This looks like the product you already have with SKU "+alike.sku+": only the zeros in front differ. If it is a different product, give it another name or SKU."
			case t.byName && t.source == "" && sku == "" && len(codes) == 0 && row.product.Family == row.product.Name && unsized[strings.ToLower(row.product.Name)]:
				row.Outcome, row.Reason = ImportSkip, "You already have “"+row.product.Name+"” without “"+row.product.Variant+"”, in your catalog or earlier in this file. Add a SKU or barcode if this is a different product."
			case t.byName && sku == "" && len(codes) == 0 && row.product.Family == "" && named[strings.ToLower(row.product.Name)]:
				// With no SKU or barcode the name is all there is to go by.
				// Without this, uploading the same file again adds every
				// such product again (#627).
				row.Outcome, row.Reason = ImportSkip, "A product with this name is already in your catalog or earlier in this file. Add a SKU or barcode if it is a different product."
			default:
				row.Outcome = ImportCreate
				if row.product.MadeToOrder && cell("stock") != "" {
					dishStock++
				}
				if p := row.product; p.Price > 0 && p.Cost > p.Price {
					if dearer++; dearest == "" {
						dearest = fmt.Sprintf("%s (row %d)", row.Name, row.Line)
					}
				}
				if alike.sku != "" && !strings.EqualFold(alike.sku, sku) {
					if zeros++; zerosAt == "" {
						zerosAt = fmt.Sprintf("%s in row %d and %s", row.product.SKU, row.Line, alike.sku)
					}
				}
				if !row.product.MadeToOrder { // a menu's drafts are counted on its own page (#1103)
					unsold[row.product.Status]++
				}
				named[strings.ToLower(row.product.Name)] = true
				if row.product.Family != "" {
					variants[variantKey(row.product)] = true
				} else {
					unsized[strings.ToLower(row.product.Name)] = true
				}
				if allDigits(sku) {
					skuNumber[strings.TrimLeft(sku, "0")] = numbered{row.product.SKU, label(row.product)}
				}
			}
			if sku != "" {
				seenSKU[sku], seenAny[sku] = true, true
			}
			for _, c := range lower {
				seenCode[c] = true
			}
			for _, c := range codes {
				seenAny[strings.ToLower(c)] = true
			}
		}
		if row.Outcome != ImportError && t.skipped[i] == "" {
			row.Doubt = t.doubts[row.Line]
			match := 0
			switch {
			case len(owners) == 1 && pack == "":
				match = owners[0]
			case len(owners) == 0 && row.SKU == "" && len(codes) == 0 && p.Family == "":
				match = nameOwner[strings.ToLower(p.Name)]
			}
			if old, ok := byID[match]; ok && match > 0 {
				compared++
				read := func(f string) bool { return cell(f) != "" }
				if why := catalogDoubt(old, p, read, row.Change); why != "" {
					farRows = append(farRows, far{len(out.Rows), why})
				}
			}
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
	// A few rows far from the catalog are pointed out one by one. Many mean
	// a column read as the wrong thing, or a list of other prices.
	if len(farRows) <= max(2, compared/10) {
		for _, f := range farRows {
			if out.Rows[f.row].Doubt == "" {
				out.Rows[f.row].Doubt = f.why
			}
		}
	} else {
		out.Notes = append(out.Notes, fmt.Sprintf("%d of the %d products you already have are priced in your file far from your catalog: by 30%% or more. If you didn't expect that, check that the right columns are read as the price and the cost.", len(farRows), compared))
	}
	if t.byName {
		for _, k := range []struct{ status, as string }{{domain.ProductStatusDraft, "as a draft"}, {domain.ProductStatusArchived, "as archived"}} {
			if n := unsold[k.status]; n > 0 {
				out.Notes = append(out.Notes, fmt.Sprintf("%d %s in %s, as your file says, so %s not for sale yet.", n, plural(n, "product comes", "products come"), k.as, plural(n, "it is", "they are")))
			}
		}
	}
	if zeros > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s from another product's only by zeros in front, such as %s. Check that they are different products.", zeros, plural(zeros, "SKU differs", "SKUs differ"), zerosAt))
	}
	if dearer > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s more than %s for, such as %s. Check that the cost is for one unit, not a whole case.",
			dearer, plural(dearer, "product costs", "products cost"), plural(dearer, "it sells", "they sell"), dearest))
	}
	if cutDescriptions > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s longer than 2,000 characters, so only the first 2,000 are kept.",
			cutDescriptions, plural(cutDescriptions, "description was", "descriptions were")))
	}
	if dishStock > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s made to order %s a stock figure in your file. A dish made to order keeps no stock, so %s left out.",
			dishStock, plural(dishStock, "dish", "dishes"), plural(dishStock, "has", "have"), plural(dishStock, "it is", "they are")))
	}
	if free > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s 0 in your file for a product that has one now. %s left as %s.", free,
			plural(free, "price or cost is", "prices or costs are"), plural(free, "It is", "They are"), plural(free, "it is", "they are")))
	}
	return out, nil
}

// madeToOrder reads a row's made-to-order cell (#1432). A blank cell follows
// the owner's answer for the whole file, and says nothing when that is no
// answer or "no": a "no" for the file adds products with stock, as before,
// and never turns an existing dish into one. said is false when nothing is
// said for this row; problem says why a cell can't be read.
func (t importTable) madeToOrder(v string) (dish, said bool, problem string) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch {
	case v == "" || blankCell[v]:
		if t.menu != nil && *t.menu {
			return true, true, ""
		}
		return false, false, ""
	case markYes[v]:
		return true, true, ""
	case markNo[v]:
		return false, true, ""
	}
	return false, false, "Made to order must be yes or no."
}

// changeTexts adds to c the texts that the row p changes on old. described is
// the file's whole description. An error says why one can't be saved.
func (t importTable) changeTexts(c *domain.ImportChange, old, p domain.Product, described string) error {
	normalizeProduct(&p)
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	// A spreadsheet changes how lines end, and that is no change.
	lines := func(s string) string {
		return strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u00a0", " ").Replace(s))
	}
	if t.update["name"] && p.Name != "" && p.Name != line(old.Name) {
		c.Name = &[2]string{old.Name, p.Name}
	}
	if t.update["brand"] && p.Brand != "" && p.Brand != line(old.Brand) {
		c.Brand = &[2]string{old.Brand, p.Brand}
	}
	if t.update["category"] && p.Category != "" && p.Category != line(old.Category) {
		c.Category = &[2]string{old.Category, p.Category}
	}
	if t.update["description"] && p.Description != "" && lines(described) != lines(old.Description) {
		c.Description = &[2]string{old.Description, p.Description}
	}
	// The same limits as the product's own page.
	check := domain.Product{Name: old.Name, Status: domain.ProductStatusActive}
	for _, x := range c.Texts() {
		switch x.Key {
		case "name":
			check.Name = x.Value[1]
		case "brand":
			check.Brand = x.Value[1]
		case "category":
			check.Category = x.Value[1]
		}
	}
	if errs := validateProduct(check); errs != nil {
		return errs
	}
	return nil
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
			plan.Rows[i].product.RequestKey = keys[i]
		}
		// Read after the plan: a row the plan skips because a repeat of
		// this form just added it is then found here.
		if made, err = s.repo.ByRequestKeys(ctx, workspaceID, keys); err != nil {
			return ImportResult{}, err
		}
	}
	var res ImportResult
	for _, row := range plan.Rows {
		if _, ok := made[row.product.RequestKey]; ok {
			res.Created++
			continue
		}
		switch row.Outcome {
		case ImportSkip:
			res.Skipped++
		case ImportError:
			res.Failed++
		case ImportCreate:
			if _, err := s.CreateProductAs(ctx, row.product, by); err != nil {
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

// importMoneyIn reads a price or cost from a file for a business in c. An
// amount in another currency is an error on its row, never taken as c.
func importMoneyIn(c currency.Currency, v, label string) (float64, string) {
	plain, err := c.PlainTyped(v)
	if err != nil {
		return 0, label + ": " + err.Error()
	}
	return importMoney(plain, label)
}

// barcodeKey is a barcode for comparing. The zeros in front of a number as
// long as a barcode carry nothing: 012000001291 and 0012000001291 are one
// product, and a spreadsheet drops them. Shorter codes are a shop's own.
func barcodeKey(b string) string {
	if len(b) >= 8 && len(b) <= 14 && allDigits(b) {
		return "number " + strings.TrimLeft(b, "0")
	}
	return strings.ToLower(b)
}

// numberKey is a code for doubting a match: a number of any length without
// the zeros in front, since a spreadsheet drops them from short ones too.
func numberKey(c string) string {
	if allDigits(c) {
		return "number " + strings.TrimLeft(c, "0")
	}
	return strings.ToLower(c)
}

// sameBarcodes are the ways to write the numbers among codes, with more or
// fewer zeros in front.
func sameBarcodes(codes []string) (out []string) {
	for _, b := range codes {
		if number, is := strings.CutPrefix(barcodeKey(b), "number "); is {
			for n := max(8, len(number)); n <= 14; n++ {
				out = append(out, strings.Repeat("0", n-len(number))+number)
			}
		}
	}
	return out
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
