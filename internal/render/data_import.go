package render

// BusinessImportView is Import my business (/data/import, #1707): every list
// in one place.
type BusinessImportView struct {
	Ready    []BusinessList // can be added from a file or a pasted list
	OneByOne []BusinessList // one record at a time for now
}

// BusinessList is one kind of record.
type BusinessList struct {
	Name    string // its file in the export, such as "income_and_expenses"
	Title   string
	Help    string
	Page    string // where the records are
	Import  string // where many are added at once, or ""
	Count   int
	Counted bool // false when the records couldn't be counted
}
