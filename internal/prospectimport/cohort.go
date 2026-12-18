package prospectimport

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed testdata/cohort001/*.json
var cohortFS embed.FS

// Named is a reviewed draft an admin can load into a private prospect.
type Named struct {
	Slug  string
	Draft Draft
}

// cohort001 is the founder's first cohort of five Garland, Texas
// businesses (issue #1107). Each draft holds only what public sources show:
// items and prices come from the business's own menu page or its own
// online store, are reference only and are never made selling prices.
// Age-restricted products are left out of every draft.
var cohort001 = []string{"heaven-n-sky", "dash-in", "state-and-main", "fortunate-son", "viva-habesha"}

// Drafts returns every reviewed draft, Delfina's Kitchen (the test
// business) first, then Cohort 001 in the founder's order.
func Drafts() ([]Named, error) {
	d, err := DelfinaDraft()
	if err != nil {
		return nil, fmt.Errorf("delfina: %w", err)
	}
	out := []Named{{Slug: "delfina", Draft: d}}
	for _, slug := range cohort001 {
		raw, err := cohortFS.ReadFile("testdata/cohort001/" + slug + ".json")
		if err != nil {
			return nil, err
		}
		var c Draft
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", slug, err)
		}
		if err := c.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", slug, err)
		}
		out = append(out, Named{Slug: slug, Draft: c})
	}
	return out, nil
}

// DraftBySlug returns the reviewed draft with that slug.
func DraftBySlug(slug string) (Draft, bool, error) {
	all, err := Drafts()
	if err != nil {
		return Draft{}, false, err
	}
	for _, n := range all {
		if n.Slug == slug {
			return n.Draft, true, nil
		}
	}
	return Draft{}, false, nil
}
