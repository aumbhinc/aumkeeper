package render

// ImportProductsView is the product import page: the upload, the preview of
// what it would do, or the result of a commit.
type ImportProductsView struct {
	// Stage is "form", "preview" or "done".
	Stage string
	// Menu offers the sample menu, for restaurants (#1298).
	Menu bool
	// Problem explains why the file could not be used.
	Problem string
	// Source names a recognised export file, such as "Shopify product
	// export file"; empty for a spreadsheet in AumKeeper's own columns.
	Source  string
	Ignored []string // columns in the file that are not used
	Notes   []string // how the file was read
	Rows    []ImportProductsRow
	Create  int
	Skip    int
	Errors  int
	// CSV carries the previewed file into the commit form, so the commit
	// adds exactly what was previewed.
	CSV string
	// RequestKey is the commit form's one-time key.
	RequestKey string

	Created, Skipped, Failed int
}

// ImportProductsRow is one spreadsheet row in the preview.
type ImportProductsRow struct {
	Line   int
	Name   string
	SKU    string
	Label  string // what happens: "Will add", "Skipped", "Fix this row"
	Reason string
}
