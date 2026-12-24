package domain

// MenuSource is a menu to read (#1103): the text of a web page, a PDF or
// photos. One of them is set.
type MenuSource struct {
	Text   string
	PDF    []byte
	Photos []ProductImage
	// Descriptions: the owner said they may use the menu's wording.
	Descriptions bool
}

// MenuDraft is what was read from a menu. Every value was printed on it.
type MenuDraft struct {
	// Currency is the mark printed with the prices ("$", "Rs", "NPR"), or
	// "" when there is none.
	Currency string
	Items    []MenuItem
	// Notes say what was left out, in the owner's words.
	Notes []string
}

// MenuItem is one thing on a menu. Price is as printed, without its
// currency, and "" when the menu shows none or it can't be read.
type MenuItem struct {
	Name, Category, Description, Price string
	// Variants are the sizes or meals the item comes in.
	Variants []MenuVariant
}

type MenuVariant struct{ Name, Price string }
