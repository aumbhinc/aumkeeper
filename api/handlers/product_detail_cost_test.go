package handlers

import "testing"

func TestNoteWithoutCost(t *testing.T) {
	cases := []struct {
		name, note, want string
	}{
		{"pack cost in the middle", "2 × Case (24 each) · Ref INV-9 · $26.88 per Case · left at back door", "2 × Case (24 each) · Ref INV-9 · left at back door"},
		{"only the cost", "$26.88 per Case", ""},
		{"per unit cost", "Ref INV-9 · $1.12 per unit · left at back door", "Ref INV-9 · left at back door"},
		{"per unit cost only", "$0.50 per unit", ""},
		{"no cost", "2 × Case (24 each) · Ref INV-9 · left at back door", "2 × Case (24 each) · Ref INV-9 · left at back door"},
		{"other reasons", "Stock count #4: counted 10, expected 12", "Stock count #4: counted 10, expected 12"},
		{"empty", "", ""},
		{"thousands", "1 × Pallet (480 each) · $1,234.50 per Pallet", "1 × Pallet (480 each)"},
		{"cut off in the cost", "2 × Case (24 each) · $26.88 per Ca…", "2 × Case (24 each)"},
		{"cut off in the amount", "2 × Case (24 each) · $26.…", "2 × Case (24 each)"},
		{"cut off in the note", "2 × Case (24 each) · $26.88 per Case · left at the back do…", "2 × Case (24 each) · left at the back do…"},
		{"price in a person's note is kept", "Ref INV-9 · paid $5 cash", "Ref INV-9 · paid $5 cash"},
	}
	for _, c := range cases {
		if got := noteWithoutCost(c.note); got != c.want {
			t.Errorf("%s: noteWithoutCost(%q) = %q, want %q", c.name, c.note, got, c.want)
		}
	}
}

func TestIsCostEvent(t *testing.T) {
	cases := []struct {
		name, summary string
		want          bool
	}{
		{"delivery", "Cost $1.00 → $1.10 from a delivery of 48 (average with 12 on hand)", true},
		{"manual edit", "Cost $1.00 → $1.25", true},
		{"manual edit with thousands", "Cost $1,000.00 → $1,250.00", true},
		{"price change", "Price $1.50 → $1.75", false},
		{"wholesale price change", "Wholesale price $1.20 → $1.30", false},
		{"name change", "Name “Cola” → “Soda”", false},
		{"pack added", "Added Case (24 can) at $30.00", false},
		{"pack changed", "Changed Case: price $30.00 → $32.00", false},
		{"transfer", "Transferred 5 from Shelf to Back", false},
		{"added", "Added the product", false},
	}
	for _, c := range cases {
		if got := isCostEvent(c.summary); got != c.want {
			t.Errorf("%s: isCostEvent(%q) = %v, want %v", c.name, c.summary, got, c.want)
		}
	}
}
