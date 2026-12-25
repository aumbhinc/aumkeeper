package routines

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
)

//go:embed library/*.json
var files embed.FS

// Package is a full set of routines for a kind of business.
type Package struct {
	Key     string
	Name    string
	About   string
	Modules []string
}

// Packages are what an owner can choose. They share modules, so a fix to
// one reaches every business that activates it later.
var Packages = []Package{
	{
		Key: "gas-station-kitchen-24h", Name: "24-hour gas station with a store and kitchen",
		About:   "Pumps, store, fried-food kitchen, cash, safety and compliance, day and night.",
		Modules: []string{"fuel", "store", "business", "kitchen"},
	},
	{
		Key: "gas-station-24h", Name: "24-hour gas station with a store",
		About:   "Pumps, store, cash, safety and compliance, day and night.",
		Modules: []string{"fuel", "store", "business"},
	},
	{
		Key: "restaurant", Name: "Restaurant or takeaway",
		About:   "Kitchen, food safety, cash, staff and compliance.",
		Modules: []string{"business", "kitchen"},
	},
}

var library = sync.OnceValues(func() (map[string][]Template, error) {
	out := map[string][]Template{}
	entries, err := files.ReadDir("library")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		data, err := files.ReadFile("library/" + e.Name())
		if err != nil {
			return nil, err
		}
		var list []Template
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&list); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		for _, t := range list {
			if err := t.Validate(); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", e.Name(), t.Key, err)
			}
			if seen[t.Key] {
				return nil, fmt.Errorf("%s: %s appears twice", e.Name(), t.Key)
			}
			seen[t.Key] = true
		}
		out[e.Name()[:len(e.Name())-len(".json")]] = list
	}
	return out, nil
})

// ErrNoPackage means no package has that key.
var ErrNoPackage = errors.New("no such package")

// Load returns a package and its routines, by category.
func Load(key string) (Package, []Template, error) {
	i := slices.IndexFunc(Packages, func(p Package) bool { return p.Key == key })
	if i < 0 {
		return Package{}, nil, ErrNoPackage
	}
	lib, err := library()
	if err != nil {
		return Package{}, nil, err
	}
	var out []Template
	for _, m := range Packages[i].Modules {
		list, ok := lib[m]
		if !ok {
			return Package{}, nil, fmt.Errorf("package %s: no module %s", key, m)
		}
		out = append(out, list...)
	}
	order := func(t Template) int {
		return slices.IndexFunc(Categories, func(c struct{ Key, Name string }) bool { return c.Key == t.Category })
	}
	slices.SortStableFunc(out, func(a, b Template) int { return order(a) - order(b) })
	return Packages[i], out, nil
}
