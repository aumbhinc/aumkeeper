package domain

// CategoryAgeTally counts, for each category of one catalog, how many
// active products are age-restricted or look it (#1639).
//
// LooksAgeRestricted goes by names, so it misses brands it doesn't know:
// "Pyramid Red 100" in a category called "TOB" looks like nothing. But a
// category where many products are caught is probably all the same kind of
// thing. A step that publishes a whole catalog therefore holds such a
// category back, and the owner publishes it by name after looking at it.
type CategoryAgeTally struct {
	restricted, total map[string]int
}

// Add counts one active product. restricted is whether it has an age limit
// or LooksAgeRestricted says it may need one. A product without a category
// isn't counted: "no category" says nothing about what it is.
func (t *CategoryAgeTally) Add(category string, restricted bool) {
	if category == "" {
		return
	}
	if t.total == nil {
		t.restricted, t.total = map[string]int{}, map[string]int{}
	}
	t.total[category]++
	if restricted {
		t.restricted[category]++
	}
}

// Restricted is how many products of the category were counted as
// age-restricted or looking it.
func (t CategoryAgeTally) Restricted(category string) int { return t.restricted[category] }

// Held says whether a whole-catalog step should leave the category's other
// products out: at least three of its products are age-restricted or look
// it, and they are at least a quarter of the category. Three, so that one
// or two odd names never hold back a whole aisle.
func (t CategoryAgeTally) Held(category string) bool {
	r := t.restricted[category]
	return r >= 3 && r*4 >= t.total[category]
}

// PublishState is what the publishing hold reads of one product.
type PublishState struct {
	ID                    int
	Name, Category, Brand string
	Active, Online        bool
	AgeLimited            bool // the owner set an age limit
}

func (p PublishState) looksAged() bool {
	return p.AgeLimited || LooksAgeRestricted(p.Name, p.Category, p.Brand) != ""
}

// held lists the products that only their category keeps back from a step
// that publishes everything.
func held(products []PublishState) map[int]bool {
	var tally CategoryAgeTally
	for _, p := range products {
		if p.Active {
			tally.Add(p.Category, p.looksAged())
		}
	}
	out := map[int]bool{}
	for _, p := range products {
		if p.Active && !p.Online && !p.looksAged() && tally.Held(p.Category) {
			out[p.ID] = true
		}
	}
	return out
}

// ReleasedByEdit names the products that the next step for everything could
// publish because of one edit, and that their category keeps back now
// (#1703): the edited product when it leaves a held category, or others when
// the category stops being held without it, or because of it. edited replaces
// the product with its ID.
func ReleasedByEdit(products []PublishState, edited PublishState) []string {
	before := held(products)
	if len(before) == 0 {
		return nil
	}
	after := make([]PublishState, len(products))
	copy(after, products)
	for i := range after {
		if after[i].ID == edited.ID {
			edited.Online, edited.AgeLimited = after[i].Online, after[i].AgeLimited
			after[i] = edited
		}
	}
	still := held(after)
	var out []string
	for _, p := range after {
		if before[p.ID] && !still[p.ID] && p.Active && !p.looksAged() {
			out = append(out, p.Name)
		}
	}
	return out
}
