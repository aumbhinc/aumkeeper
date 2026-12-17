package handlers

import (
	"reflect"
	"testing"

	"aumkeeper/internal/domain"
)

func TestStudioCategoriesFromForm(t *testing.T) {
	available := []string{"Bakery", "Drinks", "Produce"}
	form := func(pairs ...string) map[string][]string {
		f := map[string][]string{}
		for i := 0; i+1 < len(pairs); i += 2 {
			f["cat_name"] = append(f["cat_name"], pairs[i])
			f["cat_pos"] = append(f["cat_pos"], pairs[i+1])
		}
		return f
	}

	// Reordered and hidden.
	c, ok := studioCategoriesFromForm(form("Bakery", "3", "Drinks", "1", "Produce", "0"), available)
	if !ok || !reflect.DeepEqual(c.Order(), []string{"Drinks", "Bakery"}) || !reflect.DeepEqual(c.Hidden(), []string{"Produce"}) {
		t.Fatalf("got %q ok=%v", c, ok)
	}
	// Equal positions keep the form's order.
	c, ok = studioCategoriesFromForm(form("Bakery", "1", "Drinks", "1", "Produce", "1"), available)
	if !ok || c != "" {
		t.Fatalf("default order should stay unset, got %q ok=%v", c, ok)
	}
	// No rows at all is the default.
	if c, ok := studioCategoriesFromForm(map[string][]string{}, available); !ok || c != "" {
		t.Fatalf("no rows: %q %v", c, ok)
	}
	// A name that is not one of this store's categories is dropped, so a
	// forged form cannot plant text or another store's category.
	c, ok = studioCategoriesFromForm(form("Bakery", "2", "Drinks", "1", "<img src=x onerror=alert(1)>", "1", "Other store only", "0"), available)
	if !ok || !reflect.DeepEqual(c.Order(), []string{"Drinks", "Bakery"}) || len(c.Hidden()) != 0 {
		t.Fatalf("forged names: %q ok=%v", c, ok)
	}
	// Malformed input is refused.
	for name, f := range map[string]map[string][]string{
		"mismatched":   {"cat_name": {"Bakery"}, "cat_pos": {}},
		"bad position": form("Bakery", "x"),
		"negative":     form("Bakery", "-1"),
		"too high":     form("Bakery", "4"),
		"repeat":       form("Bakery", "1", "Bakery", "2"),
		"control":      form("Bak\x1fery", "1"),
	} {
		if _, ok := studioCategoriesFromForm(f, available); ok {
			t.Errorf("%s was accepted", name)
		}
	}

	// The form rows follow the draft: placed first, hidden last.
	rows := studioCategoryRows(available, domain.CategoryChoice([]string{"Produce"}, []string{"Drinks"}))
	var got []string
	for _, r := range rows {
		got = append(got, r.Name)
	}
	if !reflect.DeepEqual(got, []string{"Produce", "Bakery", "Drinks"}) || rows[0].Position != 1 || rows[1].Position != 2 || rows[2].Position != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}
