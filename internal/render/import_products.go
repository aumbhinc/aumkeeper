package render

// ImportProductsView is the product import page: the upload, the preview of
// what it would do, or the result of a commit.
type ImportProductsView struct {
	// Stage is "form", "preview" or "done".
	Stage string
	// Problem explains why the file could not be used.
	Problem string
	Rows    []ImportProductsRow
	Create  int
	Skip    int
	Errors  int
	// CSV carries the previewed file into the commit form, so the commit
	// adds exactly what was previewed.
	CSV string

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
