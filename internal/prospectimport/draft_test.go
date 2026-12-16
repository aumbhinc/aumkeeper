package prospectimport

import "testing"

func TestDraftValidate(t *testing.T) {
	price := int64(599)
	item := MenuItem{Name: "Huevos Rancheros", Category: "Breakfast", HistoricalPriceCents: &price, Source: "https://example.com/menu"}
	draft := Draft{Name: "Restaurant", Address: "Texas", Menu: []MenuItem{item}}
	if err := draft.Validate(); err != nil {
		t.Fatal(err)
	}
	duplicate := item
	duplicate.Name = " huevos  rancheros "
	draft.Menu = append(draft.Menu, duplicate)
	if draft.Validate() == nil {
		t.Fatal("duplicate accepted")
	}
	draft.Menu = []MenuItem{item}
	draft.Menu[0].Source = ""
	if draft.Validate() == nil {
		t.Fatal("missing provenance accepted")
	}
	draft.Menu[0] = item
	negative := int64(-1)
	draft.Menu[0].HistoricalPriceCents = &negative
	if draft.Validate() == nil {
		t.Fatal("negative price accepted")
	}
	draft.Menu[0] = item
	draft.Menu[0].HistoricalPriceCents = nil
	if err := draft.Validate(); err != nil {
		t.Fatal("unknown price must remain permissible", err)
	}
}
