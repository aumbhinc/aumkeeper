package domain

import (
	"errors"
	"testing"
)

func burgerChoices() []ChoiceGroup {
	return []ChoiceGroup{
		{ID: 1, Name: "Which side?", Required: true, Choices: []Choice{{ID: 11, Name: "Fries"}, {ID: 12, Name: "Salad", PriceCents: 50}}},
		{ID: 2, Name: "Extras", MaxPicks: 2, Choices: []Choice{{ID: 21, Name: "Cheese", PriceCents: 75}, {ID: 22, Name: "Bacon", PriceCents: 150}, {ID: 23, Name: "Onions"}}},
	}
}

func TestPickChoices(t *testing.T) {
	g := burgerChoices()
	// Picked in any order, sold in the menu's order, priced in cents.
	picked, extra, err := PickChoices(g, []int{21, 12}, true)
	if err != nil || extra != 125 || len(picked) != 2 || picked[0].Name != "Salad" || picked[1] != (PickedChoice{ChoiceID: 21, Group: "Extras", Name: "Cheese", PriceCents: 75}) {
		t.Fatalf("salad and cheese: %+v %d %v", picked, extra, err)
	}
	if WithChoices("Burger", picked) != "Burger (Salad, Cheese)" || WithChoices("Burger", nil) != "Burger" {
		t.Errorf("label: %q", WithChoices("Burger", picked))
	}
	var missing *ChoiceMissingError
	if _, _, err := PickChoices(g, []int{21}, true); !errors.As(err, &missing) || missing.Group != "Which side?" {
		t.Errorf("no side online: %v", err)
	}
	if _, extra, err := PickChoices(g, nil, false); err != nil || extra != 0 {
		t.Errorf("at the counter, nothing asked: %d %v", extra, err)
	}
	var many *ChoiceTooManyError
	if _, _, err := PickChoices(g, []int{11, 12}, true); !errors.As(err, &many) || many.Max != 1 {
		t.Errorf("two sides: %v", err)
	}
	if _, _, err := PickChoices(g, []int{11, 21, 22, 23}, true); !errors.As(err, &many) || many.Max != 2 {
		t.Errorf("three extras: %v", err)
	}
	for _, bad := range [][]int{{11, 99}, {11, -1}, {11, 0}} {
		if _, _, err := PickChoices(g, bad, true); !errors.Is(err, ErrChoiceUnknown) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if _, _, err := PickChoices(g, []int{11, 21, 21}, true); !errors.Is(err, ErrChoiceRepeated) {
		t.Errorf("cheese twice: %v", err)
	}
	if _, _, err := PickChoices(nil, []int{11}, false); !errors.Is(err, ErrChoiceUnknown) {
		t.Errorf("a product with no choices: %v", err)
	}
	// Any number of extras when no limit is set.
	g[1].MaxPicks = 0
	if _, extra, err := PickChoices(g, []int{11, 21, 22, 23}, true); err != nil || extra != 225 {
		t.Errorf("no limit: %d %v", extra, err)
	}
}

func TestValidChoiceGroup(t *testing.T) {
	ok := burgerChoices()[1]
	if r := ValidChoiceGroup(ok); r != "" {
		t.Fatalf("a good group: %s", r)
	}
	for name, change := range map[string]func(*ChoiceGroup){
		"no name":        func(g *ChoiceGroup) { g.Name = "  " },
		"no choices":     func(g *ChoiceGroup) { g.Choices = nil },
		"required max":   func(g *ChoiceGroup) { g.Required = true },
		"max too high":   func(g *ChoiceGroup) { g.MaxPicks = 21 },
		"negative price": func(g *ChoiceGroup) { g.Choices[0].PriceCents = -1 },
		"twice":          func(g *ChoiceGroup) { g.Choices[1].Name = " cheese" },
		"blank choice":   func(g *ChoiceGroup) { g.Choices[2].Name = "" },
	} {
		g := burgerChoices()[1]
		change(&g)
		if ValidChoiceGroup(g) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}
