package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
)

// Limits for a catalog import: a spreadsheet of a few hundred products.
const (
	MaxImportBytes = 1 << 20
	MaxImportRows  = 500
)

// Outcomes of one spreadsheet row.
const (
	ImportCreate = "create" // will be added
	ImportSkip   = "skip"   // already in the catalog, or repeats an earlier row
	ImportError  = "error"  // not valid; fix the row and preview again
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
}

// ImportPreview is what an import of a spreadsheet would do. Nothing is
// saved until CommitImport runs.
type ImportPreview struct {
	Rows   []ImportRow
	Create int
	Skip   int
	Errors int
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

// ParseImportFile reads a spreadsheet exported as CSV. The first row names
// the columns; only name is required.
func ParseImportFile(src []byte) ([][]string, map[string]int, error) {
	if len(src) > MaxImportBytes {
		return nil, nil, fmt.Errorf("%w: the file is larger than 1 MB", ErrImportFile)
	}
	r := csv.NewReader(bytes.NewReader(src))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	records, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("%w: it could not be read as CSV (%v)", ErrImportFile, err)
	}
	if len(records) == 0 {
		return nil, nil, fmt.Errorf("%w: the file is empty", ErrImportFile)
	}
	cols := map[string]int{}
	for i, h := range records[0] {
		if field, ok := importColumns[strings.ToLower(strings.TrimSpace(h))]; ok {
			if _, dup := cols[field]; !dup {
				cols[field] = i
			}
		}
	}
	if _, ok := cols["name"]; !ok {
		return nil, nil, fmt.Errorf("%w: the first row needs a column named name or product name", ErrImportFile)
	}
	body := records[1:]
	if len(body) > MaxImportRows {
		return nil, nil, fmt.Errorf("%w: import up to %d products at a time", ErrImportFile, MaxImportRows)
	}
	return body, cols, nil
}

// PlanImport checks each row against validation and the workspace's current
// catalog. It changes nothing.
func (s *ProductService) PlanImport(ctx context.Context, workspaceID int, src []byte) (ImportPreview, error) {
	if workspaceID <= 0 {
		return ImportPreview{}, ErrNoWorkspace
	}
	body, cols, err := ParseImportFile(src)
	if err != nil {
		return ImportPreview{}, err
	}
	existing, err := s.ListProducts(ctx, workspaceID)
	if err != nil {
		return ImportPreview{}, err
	}
	variants := map[[2]string]bool{}
	variantKey := func(p domain.Product) [2]string {
		return [2]string{strings.ToLower(p.Family), strings.ToLower(p.Variant)}
	}
	skuOwner := map[string]string{}
	codeOwner := map[string]string{}
	for _, p := range existing {
		if p.Family != "" {
			variants[variantKey(p)] = true
		}
		skuOwner[strings.ToLower(p.SKU)] = p.Name
		for _, b := range p.Barcodes {
			codeOwner[strings.ToLower(b)] = p.Name
		}
	}
	seenSKU := map[string]bool{}
	seenCode := map[string]bool{}

	var out ImportPreview
	for i, rec := range body {
		row := ImportRow{Line: i + 2}
		cell := func(field string) string {
			if c, ok := cols[field]; ok && c < len(rec) {
				return strings.TrimSpace(rec[c])
			}
			return ""
		}
		row.Name, row.SKU = cell("name"), cell("sku")
		barcode := cell("barcode")
		p := domain.Product{
			WorkspaceID: workspaceID, Name: row.Name, SKU: row.SKU, Brand: cell("brand"), Category: cell("category"), Description: cell("description"), Unit: cell("unit"), Status: domain.ProductStatusActive,
		}
		p.Family, p.Variant, p.Manufacturer, p.PartNumber = cell("family"), cell("variant"), cell("manufacturer"), cell("part")
		if p.Variant != "" {
			row.Name += " · " + p.Variant
		}
		attrs, attrErr := domain.ParseAttributes(cell("specifications"))
		p.Attributes = attrs
		if barcode != "" {
			p.Barcodes = []string{barcode}
		}
		var parseErr string
		p.Price, parseErr = importMoney(cell("price"), "Price")
		if parseErr == "" {
			p.Cost, parseErr = importMoney(cell("cost"), "Cost")
		}
		if parseErr == "" {
			if v := cell("stock"); v != "" {
				n, err := strconv.Atoi(strings.ReplaceAll(v, ",", ""))
				if err != nil || n < 0 {
					parseErr = "Opening stock must be a whole number, zero or more."
				}
				p.StockQuantity = n
			}
		}
		row.product = p

		switch {
		case attrErr != nil:
			row.Outcome, row.Reason = ImportError, attrErr.Error()
		case parseErr != "":
			row.Outcome, row.Reason = ImportError, parseErr
		default:
			normalizeProduct(&row.product)
			if errs := validateProduct(row.product); errs != nil {
				row.Outcome, row.Reason = ImportError, errs.Error()
				break
			}
			sku := strings.ToLower(row.product.SKU)
			code := strings.ToLower(barcode)
			switch {
			case row.product.Family != "" && variants[variantKey(row.product)]:
				row.Outcome, row.Reason = ImportSkip, "This family already has that variant."
			case sku != "" && seenSKU[sku]:
				row.Outcome, row.Reason = ImportSkip, "Repeats an earlier row in this file."
			case code != "" && seenCode[code]:
				row.Outcome, row.Reason = ImportSkip, "Barcode repeats an earlier row in this file."
			case sku != "" && skuOwner[sku] != "":
				row.Outcome, row.Reason = ImportSkip, "SKU is already used by "+skuOwner[sku]+". Existing products are not changed."
			case code != "" && codeOwner[code] != "":
				row.Outcome, row.Reason = ImportSkip, "Barcode is already used by "+codeOwner[code]+". Existing products are not changed."
			default:
				row.Outcome = ImportCreate
				if row.product.Family != "" {
					variants[variantKey(row.product)] = true
				}
			}
			if sku != "" {
				seenSKU[sku] = true
			}
			if code != "" {
				seenCode[code] = true
			}
		}
		switch row.Outcome {
		case ImportCreate:
			out.Create++
		case ImportSkip:
			out.Skip++
		case ImportError:
			out.Errors++
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// CommitImport adds the rows the plan marks as creatable. It runs the same
// plan first, so a retry after a partial import skips what is already there.
func (s *ProductService) CommitImport(ctx context.Context, workspaceID int, src []byte, by domain.User) (ImportResult, error) {
	plan, err := s.PlanImport(ctx, workspaceID, src)
	if err != nil {
		return ImportResult{}, err
	}
	var res ImportResult
	for _, row := range plan.Rows {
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

// importMoney reads a price or cost such as "12.50" or "$1,250".
func importMoney(v, label string) (float64, string) {
	if v == "" {
		return 0, ""
	}
	f, err := strconv.ParseFloat(strings.NewReplacer("$", "", ",", "").Replace(v), 64)
	if err != nil || f < 0 {
		return 0, label + " must be an amount such as 12.50."
	}
	return f, ""
}
