package domain

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestStoreCategoriesRoundTripAndApply(t *testing.T) {
	raw := `{"categories":{"order":[" Drinks ","Bakery"],"hidden":["Seasonal"]}}`
	th, err := DecodeStoreTheme([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if want := CategoryChoice([]string{"Drinks", "Bakery"}, []string{"Seasonal"}); th.Categories != want {
		t.Fatalf("got %q", th.Categories)
	}
	b, err := json.Marshal(th)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecodeStoreTheme(b)
	if err != nil || again != th {
		t.Fatalf("round trip: %v %+v", err, again)
	}
	// Commas, quotes and angle-bracket-free punctuation are fine in a name.
	if _, err := DecodeStoreTheme([]byte(`{"categories":{"order":["Salsas, moles & más"]}}`)); err != nil {
		t.Fatal(err)
	}

	// Placed categories come first in the owner's order, unplaced ones
	// follow, hidden and vanished ones are left out.
	got := th.Categories.Apply([]string{"Bakery", "Drinks", "Produce", "Seasonal"})
	if want := []string{"Drinks", "Bakery", "Produce"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Apply = %v, want %v", got, want)
	}
	if got := StoreCategories("").Apply([]string{"A", "B"}); !reflect.DeepEqual(got, []string{"A", "B"}) {
		t.Fatalf("default Apply = %v", got)
	}
	if got := th.Categories.Apply(nil); len(got) != 0 {
		t.Fatalf("Apply(nil) = %v", got)
	}
}

func TestStoreCategoriesZeroValueIsOmitted(t *testing.T) {
	if b, _ := json.Marshal(StoreTheme{}); string(b) != `{"hero":{}}` {
		t.Fatalf("zero theme = %s", b)
	}
	if !(StoreTheme{}).Equal(StoreTheme{Categories: ""}) {
		t.Fatal("equal themes differ")
	}
	if (StoreTheme{}).Equal(StoreTheme{Categories: CategoryChoice([]string{"A"}, nil)}) {
		t.Fatal("a category order should make a theme differ")
	}
}

func TestStoreCategoriesRefuses(t *testing.T) {
	many := make([]string, MaxStoreCategories+1)
	for i := range many {
		many[i] = "c" + strings.Repeat("x", i)
	}
	manyJSON, _ := json.Marshal(many)
	long := strings.Repeat("a", MaxStoreCategoryRunes+1)
	for _, raw := range []string{
		`{"categories":{"order":["<script>x</script>"]}}`, // markup
		`{"categories":{"order":["a\u0000b"]}}`,           // control characters
		`{"categories":{"order":["a\u001fb"]}}`,           // our separator
		`{"categories":{"hidden":["a\u001eb"]}}`,
		`{"categories":{"order":[""]}}`,                     // empty name
		`{"categories":{"order":["  "]}}`,                   // blank name
		`{"categories":{"order":["A","A"]}}`,                // twice
		`{"categories":{"order":["A"],"hidden":["A"]}}`,     // placed and hidden
		`{"categories":{"order":["` + long + `"]}}`,         // too long
		`{"categories":{"order":` + string(manyJSON) + `}}`, // too many
		`{"categories":{"price":1}}`,                        // unknown field
		`{"categories":["A"]}`,                              // wrong shape
		`{"categories":"A,B"}`,
	} {
		if _, err := DecodeStoreTheme([]byte(raw)); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%.70s: err = %v, want ErrInvalidStoreTheme", raw, err)
		}
	}
}
