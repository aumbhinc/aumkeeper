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
	for _, invalid := range []url.Values{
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
