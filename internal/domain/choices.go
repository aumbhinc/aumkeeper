package domain

import (
	"errors"
	"fmt"
	"strings"
)

// Dishes, part 1 (#1555): choices on a dish.
//
// A ChoiceGroup asks one question about a product. A required group
// ("Which side?") takes exactly one choice; an optional group ("Extras")
// takes none up to MaxPicks (any number when 0). A choice may cost more
// (PriceCents, integer cents). The server alone works out what choices
// cost: a cart or a form sends only which choices were picked.

// Limits on what an owner can set up.
const (
	ChoiceNameMax       = 60
	ChoiceGroupsMax     = 10 // groups per product
	ChoicesPerGroupMax  = 30
	ChoicePriceMaxCents = 100_000_000
	ChoicePicksMax      = 20
)

// ChoiceGroup is one question about a product, with its live choices.
type ChoiceGroup struct {
	ID        int
	ProductID int
	Name      string
	Required  bool
	MaxPicks  int // optional groups only; 0 is any number
	Choices   []Choice
}

// Choice is one answer to a ChoiceGroup.
type Choice struct {
	ID         int
	Name       string
	PriceCents int64
}

// PickedChoice is a choice as sold: what the line keeps when it is sold, so
// that changing the menu never changes a past order.
type PickedChoice struct {
	ChoiceID   int
	Group      string
	Name       string
	PriceCents int64
}

// Why picked choices were refused.
var (
	ErrChoiceUnknown  = errors.New("a choice that this product doesn't offer")
	ErrChoiceRepeated = errors.New("the same choice picked twice")
)

// ChoiceMissingError is a required question with no answer.
type ChoiceMissingError struct{ Group string }

func (e *ChoiceMissingError) Error() string { return "choose one: " + e.Group }

// ChoiceTooManyError is a question answered more often than it allows.
type ChoiceTooManyError struct {
	Group string
	Max   int
}

func (e *ChoiceTooManyError) Error() string {
	return fmt.Sprintf("%s: choose at most %d", e.Group, e.Max)
}

// PickChoices checks picked (choice IDs, as sent) against a product's
// groups and returns them as sold, in the groups' order, with what they add
// to one unit's price. Every required group needs exactly one choice; an
// optional one at most MaxPicks. A choice the product doesn't offer now
// (another product's, another business's, or removed) is refused, never
// skipped. requireAll is false for a counter sale, which has no way to ask
// yet: a required group left unanswered is then allowed.
func PickChoices(groups []ChoiceGroup, picked []int, requireAll bool) ([]PickedChoice, int64, error) {
	seen := map[int]bool{}
	for _, id := range picked {
		if seen[id] {
			return nil, 0, ErrChoiceRepeated
		}
		seen[id] = true
	}
	var out []PickedChoice
	var extra int64
	used := 0
	for _, g := range groups {
		n := 0
		for _, c := range g.Choices {
			if !seen[c.ID] {
				continue
			}
			n++
			used++
			extra += c.PriceCents
			out = append(out, PickedChoice{ChoiceID: c.ID, Group: g.Name, Name: c.Name, PriceCents: c.PriceCents})
		}
		switch {
		case g.Required && n == 0 && requireAll:
			return nil, 0, &ChoiceMissingError{Group: g.Name}
		case g.Required && n > 1:
			return nil, 0, &ChoiceTooManyError{Group: g.Name, Max: 1}
		case !g.Required && g.MaxPicks > 0 && n > g.MaxPicks:
			return nil, 0, &ChoiceTooManyError{Group: g.Name, Max: g.MaxPicks}
		}
	}
	if used != len(picked) {
		return nil, 0, ErrChoiceUnknown
	}
	return out, extra, nil
}

// ChoicesLabel is how picked choices read after the dish's name on an order
// line, a receipt, an email or the pickup list: "Fries, extra cheese". The
// prices are on the line's own price, which includes them.
func ChoicesLabel(picked []PickedChoice) string {
	names := make([]string, len(picked))
	for i, c := range picked {
		names[i] = c.Name
	}
	return strings.Join(names, ", ")
}

// WithChoices is the name an order line keeps: the dish, then what was
// chosen in brackets, so every page and file that shows the line shows the
// choices too.
func WithChoices(name string, picked []PickedChoice) string {
	if len(picked) == 0 {
		return name
	}
	return name + " (" + ChoicesLabel(picked) + ")"
}

// ValidChoiceGroup checks what an owner set up. It returns the problem in
// words an owner reads, or "" when it can be saved.
func ValidChoiceGroup(g ChoiceGroup) string {
	name := strings.TrimSpace(g.Name)
	switch {
	case name == "" || len([]rune(name)) > ChoiceNameMax:
		return fmt.Sprintf("Give the question a name of up to %d characters, such as Which side?", ChoiceNameMax)
	case len(g.Choices) == 0:
		return "Add at least one choice."
	case len(g.Choices) > ChoicesPerGroupMax:
		return fmt.Sprintf("A question can have up to %d choices.", ChoicesPerGroupMax)
	case g.Required && g.MaxPicks != 0:
		return "A required choice is always exactly one."
	case g.MaxPicks < 0 || g.MaxPicks > ChoicePicksMax:
		return fmt.Sprintf("Allow from 1 to %d extras, or any number.", ChoicePicksMax)
	}
	names := map[string]bool{}
	for _, c := range g.Choices {
		n := strings.TrimSpace(c.Name)
		switch {
		case n == "" || len([]rune(n)) > ChoiceNameMax:
			return fmt.Sprintf("Give each choice a name of up to %d characters.", ChoiceNameMax)
		case names[strings.ToLower(n)]:
			return n + " is listed twice."
		case c.PriceCents < 0 || c.PriceCents > ChoicePriceMaxCents:
			return "Enter each extra price as an amount of 0 or more, such as 0.75."
		}
		names[strings.ToLower(n)] = true
	}
	return ""
}
