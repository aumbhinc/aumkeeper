package handlers

import (
	"net/url"
	"strconv"
	"testing"
)

func TestParseCartQuantities(t *testing.T) {
	form := make(url.Values)
	for i := 1; i <= 100; i++ {
		form.Set("qty_"+strconv.Itoa(i), "0")
	}
	form.Set("qty_99", "2")
	form.Set("qty_1", "1")
	items, err := parseCartQuantities(form)
	if err != nil || len(items) != 2 || items[0].ID != 1 || items[1].Quantity != 2 {
		t.Fatalf("unexpected cart: %v, %v", items, err)
	}
	// A cleared box is none of that item; the others still count (#1362).
	items, err = parseCartQuantities(url.Values{"qty_1": {""}, "qty_2": {"3"}})
	if err != nil || len(items) != 1 || items[0] != (cartQuantity{ID: 2, Quantity: 3}) {
		t.Fatalf("a blank quantity: %v, %v", items, err)
	}
	for _, invalid := range []url.Values{
		{"qty_1": {" "}},
		{"qty_1": {"two"}},
		{"qty_01": {"1"}},
		{"qty_1": {"-1"}},
		{"qty_1": {"101"}},
		{"qty_1": {"1", "2"}},
		{"price": {"1"}},
	} {
		if _, err := parseCartQuantities(invalid); err == nil {
			t.Errorf("accepted invalid cart: %v", invalid)
		}
	}
	for i := 1; i <= 51; i++ {
		form.Set("qty_"+strconv.Itoa(i), "1")
	}
	if _, err := parseCartQuantities(form); err == nil {
		t.Fatal("accepted more than 50 selected items")
	}
}
