package prospectimport

import (
	"net/url"
	"strings"
	"testing"
)

func TestCohort001Drafts(t *testing.T) {
	all, err := Drafts()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 || all[0].Slug != "delfina" {
		t.Fatalf("want Delfina then five cohort drafts, got %d", len(all))
	}
	// Only the business's own menu page or its own online store.
	allowed := map[string]bool{"order.online": true, "fortunatesontx.com": true, "github.com": true}
	// Words that would mean an age-restricted product slipped in.
	restricted := []string{"beer", "wine", "ale", "lager", "ipa", "cocktail", "margarita", "sangria", "vodka", "whiskey", "jameson", "tequila", "seltzer", "cider", "mimosa", "prosecco", "stout", "vape", "cigar", "tobacco", "hookah", "kratom", "thc", "cbd"}
	for _, n := range all[1:] {
		d := n.Draft
		if d.TimeZone != "America/Chicago" || !strings.Contains(d.Address, "Garland, TX") || d.Category == "" {
			t.Errorf("%s: profile incomplete: %+v", n.Slug, d)
		}
		if d.Phone != "" {
			t.Errorf("%s: no phone was verified, none may be set", n.Slug)
		}
		for _, it := range d.Menu {
			u, _ := url.Parse(it.Source)
			if !allowed[u.Hostname()] {
				t.Errorf("%s: %s comes from %s", n.Slug, it.Name, u.Hostname())
			}
			if it.HistoricalPriceCents == nil || *it.HistoricalPriceCents <= 0 {
				t.Errorf("%s: %s has no sourced price", n.Slug, it.Name)
			}
			// Ginger ale and ginger beer are soft drinks.
			text := strings.NewReplacer("ginger ale", "", "ginger beer", "").Replace(strings.ToLower(it.Name + " " + it.Category))
			words := strings.FieldsFunc(text, func(r rune) bool {
				return !(r >= 'a' && r <= 'z')
			})
			for _, w := range words {
				for _, bad := range restricted {
					if w == bad {
						t.Errorf("%s: restricted product %q in draft", n.Slug, it.Name)
					}
				}
			}
		}
	}
	h, ok, err := DraftBySlug("heaven-n-sky")
	if err != nil || !ok || !h.Restricted || len(h.Menu) != 0 {
		t.Fatalf("smoke shop must be restricted with no items: %+v %v %v", h, ok, err)
	}
	if _, ok, _ := DraftBySlug("nope"); ok {
		t.Fatal("unknown slug found")
	}
}
