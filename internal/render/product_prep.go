package render

// ProductPrepView is the usual preparation time section of a product page
// (#1555). Minutes is what the box shows: the saved time, "" for none, or
// what the owner typed when it was refused.
type ProductPrepView struct {
	Minutes string
	Saved   string // the saved time in words, "" for none
}
