package render

// ProductChoicesView is the choices section of a product page (#1555): the
// questions customers answer when they order it online.
type ProductChoicesView struct {
	Groups []ChoiceGroupForm
	New    ChoiceGroupForm // the empty form that adds a question
	Max    bool            // the product has as many questions as allowed
	// Refused is set when one of the forms shows why it wasn't saved, so
	// the section doesn't say it twice.
	Refused bool
}

// ChoiceGroupForm is one question as the owner edits it. Lines holds one
// choice per line, an extra price after a plus sign: "Cheese +0.75".
type ChoiceGroupForm struct {
	ProductID int
	ID        int
	Name      string
	Required  bool
	MaxPicks  string // "" for any number
	Lines     string
	Summary   string // how the question reads to a customer
	Error     string
}
