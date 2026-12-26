package domain

import (
	"fmt"
	"slices"
	"testing"
)

// One product's edit is stopped when it would let the next "publish
// everything" take a product online that its category keeps back (#1703).
func TestReleasedByEdit(t *testing.T) {
	item := func(id int, name, category string) PublishState {
		return PublishState{ID: id, Name: name, Category: category, Active: true}
	}
	catalog := func() []PublishState {
		all := []PublishState{item(1, "Marlboro Red", "TOB"), item(2, "Marlboro Gold", "TOB"), item(3, "Marlboro Menthol", "TOB"),
			item(4, "Pyramid Red 100", "TOB"), item(5, "Pretzels", "Snacks"), item(6, "Chips", "")}
		return all
	}
	diluted := func() []PublishState { // 3 of 12: one more item lifts the hold
		all := catalog()
		for i := range 8 {
			all = append(all, item(100+i, fmt.Sprintf("Item %d", i), "TOB"))
		}
		return all
	}
	for _, c := range []struct {
		name     string
		products []PublishState
		change   func(*PublishState)
		id       int
		want     []string
	}{
		{"out of the held category", catalog(), func(p *PublishState) { p.Category = "Snacks" }, 4, []string{"Pyramid Red 100"}},
		{"to no category", catalog(), func(p *PublishState) { p.Category = "" }, 4, []string{"Pyramid Red 100"}},
		{"a cigarette leaves, and the rest are no longer held", catalog(), func(p *PublishState) { p.Category = "Counter" }, 1, []string{"Pyramid Red 100"}},
		{"a cigarette is renamed", catalog(), func(p *PublishState) { p.Name = "Red box" }, 2, []string{"Pyramid Red 100"}},
		{"a cigarette is archived", catalog(), func(p *PublishState) { p.Active = false }, 3, []string{"Pyramid Red 100"}},
		{"another aisle's product is added to it", diluted(), func(p *PublishState) { p.Category = "TOB" }, 5,
			[]string{"Pyramid Red 100", "Item 0", "Item 1", "Item 2", "Item 3", "Item 4", "Item 5", "Item 6", "Item 7"}},
		{"nothing about it changes", catalog(), func(*PublishState) {}, 4, nil},
		{"a new name in the same category", catalog(), func(p *PublishState) { p.Name = "Pyramid 100s" }, 4, nil},
		{"to a category that names tobacco", catalog(), func(p *PublishState) { p.Category = "Cigarettes" }, 4, nil},
		{"the held one is archived", catalog(), func(p *PublishState) { p.Active = false }, 4, nil},
		{"an ordinary product", catalog(), func(p *PublishState) { p.Category = "Candy" }, 5, nil},
	} {
		i := slices.IndexFunc(c.products, func(p PublishState) bool { return p.ID == c.id })
		edited := c.products[i]
		c.change(&edited)
		if got := ReleasedByEdit(c.products, edited); !slices.Equal(got, c.want) {
			t.Errorf("%s: releases %v, want %v", c.name, got, c.want)
		}
	}
	// One with an age limit, or online already, is not released by anything.
	for _, set := range []func(*PublishState){func(p *PublishState) { p.AgeLimited = true }, func(p *PublishState) { p.Online = true }} {
		all := catalog()
		set(&all[3])
		if got := ReleasedByEdit(all, item(4, "Pyramid Red 100", "Snacks")); len(got) != 0 {
			t.Errorf("released %v", got)
		}
	}
}
