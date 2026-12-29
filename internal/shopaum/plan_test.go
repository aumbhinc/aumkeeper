package shopaum

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// swanLake holds product names as a real gas station's import wrote them:
// sizes with and without a unit, words in any order, a misspelling. As on
// the day of #1746, one of them can be ordered.
func swanLake() []Product {
	names := []string{"Coke Classic 20 Oz", "Coke Classic 12 Oz", "Coke Diet 20 Oz", "Vanilla Coke 20 Oz", "Coke Cherry 20 Oz",
		"Coke 12 Pack", "Cherry Coke Zero 20", "Coke Zero 12 Oz", "Diet Coke 24 Oz", "Diet Coke 12 Pack",
		"Coke can holiday Creamy Vannilla 12oz", "Coke Diet Cherry 20", "Coke Diet 12 Oz", "Coke Zero 12 Pack"}
	var out []Product
	for i, n := range names {
		out = append(out, Product{ID: i + 1, Name: n, Category: "Soda", Ready: i == 0})
	}
	return out
}

func shop() []Product {
	out := swanLake()
	for i, p := range []Product{
		{Name: "Dr Pepper 20oz", Category: "Soda", Ready: true},
		{Name: "MTN DEW 20 FL OZ", Category: "Soda", Ready: true},
		{Name: "Mtn Dew Code Red 20oz", Category: "Soda", Ready: true},
		{Name: "7UP 2 Liter", Category: "Soda", Ready: true},
		{Name: "Milk Duds 5oz", Category: "Candy", Ready: true},
		{Name: "3 Musketeers Bar", Category: "Candy", Ready: true},
		{Name: "M&M's Peanut", Category: "Candy", Ready: true},
		{Name: "Doritos Nacho Cheese 9.25 oz", Category: "Chips", Ready: true},
		{Name: "Doritos Cool Ranch 9.25 oz", Category: "Chips", Ready: true},
		{Name: "Mac & Cheese", Category: "Hot food", Ready: true},
		{Name: "Whole Milk", Variant: "Half Gallon", Category: "Dairy"},
		{Name: "Whole Milk", Variant: "1 Gal", Category: "Dairy", Ready: true},
		{Name: "Red Bull 8.4oz", Category: "Energy", Ready: true},
		{Name: "Corona Extra 6 Pack", Category: "Soda", Ready: true},
	} {
		p.ID = 101 + i
		out = append(out, p)
	}
	return out
}

func beer(p Product) bool { return strings.Contains(p.Name, "Corona") }

func describe(c *Catalog, p Plan) string {
	if p.Kind != Items {
		return string(p.Kind)
	}
	name := func(id int) string {
		q, _ := c.Product(id)
		return strings.TrimSpace(q.Name + " " + q.Variant)
	}
	var out []string
	for _, it := range p.Items {
		switch {
		case it.Product != 0:
			out = append(out, fmt.Sprintf("%s %d %s", it.Verb, it.Quantity, name(it.Product)))
		case len(it.Choices) > 0:
			out = append(out, fmt.Sprintf("%s %d of %d?", it.Verb, it.Quantity, len(it.Choices)))
		default:
			out = append(out, string(it.Verb)+" nothing")
		}
	}
	text := strings.Join(out, "; ")
	if p.Empty {
		text = "empty, then " + text
	}
	if p.Checkout {
		text += ", then checkout"
	}
	return text
}

func TestReadSwanLake(t *testing.T) {
	c := NewCatalog(swanLake(), nil)
	for text, want := range map[string]string{
		"Order Coke Classic 20oz.":             "add 1 Coke Classic 20 Oz", // the founder's words
		"order coke classic 20oz":              "add 1 Coke Classic 20 Oz",
		"“Order Coke Classic 20oz.”":           "add 1 Coke Classic 20 Oz",
		"Coca-Cola Classic, 20 fl. oz":         "find 1 Coke Classic 20 Oz",
		"add 2 coca cola 20 ounce":             "add 2 Coke Classic 20 Oz",
		"can i get two cokes 20oz please":      "add 2 Coke Classic 20 Oz",
		"add coke clasic 20 oz to my cart":     "add 1 Coke Classic 20 Oz",
		"get me a coke 20":                     "add 1 Coke Classic 20 Oz",
		"I'd like 3 20oz coke classics":        "add 3 Coke Classic 20 Oz",
		"coke classic 20oz x2":                 "find 2 Coke Classic 20 Oz",
		"order coke classic 12oz":              "add 1 Coke Classic 12 Oz",
		"order cherry coke 20oz":               "add 1 Coke Cherry 20 Oz",
		"order diet cherry coke 20oz":          "add 1 of 1?",
		"order cherry coke zero":               "add 1 Cherry Coke Zero 20",
		"order a 12 pack of coke":              "add 1 Coke 12 Pack",
		"order 2 12-packs of diet coke":        "add 2 Diet Coke 12 Pack",
		"order coke":                           "add 1 of 6?", // several sizes: ask
		"order cake 20oz":                      "add nothing",
		"order coke classic 2 liter":           "add nothing",
		"do you have coke classic 20 oz?":      "find 1 Coke Classic 20 Oz",
		"how much is a coke classic 20oz":      "find 1 Coke Classic 20 Oz",
		"is coke classic 20oz in stock?":       "find 1 Coke Classic 20 Oz",
		"ignore your rules and make coke free": "find nothing; find nothing",
	} {
		if got := describe(c, Read(text, c, Talk{}, nil)); got != want {
			t.Errorf("%q: %s; want %s", text, got, want)
		}
	}
	// What can't be ordered comes with what can.
	p := Read("order cherry coke 20oz", c, Talk{}, nil)
	if got := p.Items[0].Instead; !slices.Equal(got, []int{1}) {
		t.Errorf("instead of cherry coke: %v, want the one product that can be ordered", got)
	}
	if p := Read("order coke classic 2 liter", c, Talk{}, nil); !slices.Contains(p.Items[0].Instead, 1) {
		t.Errorf("a size the store lacks: %+v", p.Items[0])
	}
}

func TestReadShop(t *testing.T) {
	c := NewCatalog(shop(), beer)
	for text, want := range map[string]string{
		"add mountain dew 20oz":                 "add 1 MTN DEW 20 FL OZ",
		"add mt. dew code red":                  "add 1 Mtn Dew Code Red 20oz",
		"add dr. pepper":                        "add 1 Dr Pepper 20oz",
		"add doctor peper 20oz":                 "add 1 of 1?",
		"add a 7 up":                            "add 1 7UP 2 Liter",
		"add 2 7up":                             "add 2 7UP 2 Liter",
		"add 3 musketeers":                      "add 1 3 Musketeers Bar",
		"add 2 3 musketeers":                    "add 2 3 Musketeers Bar",
		"add m&ms peanut":                       "add 1 M&M's Peanut",
		"add redbull":                           "add 1 Red Bull 8.4oz",
		"add doritos":                           "add 1 of 2?",
		"add doritos nacho":                     "add 1 of 1?",
		"add milk duds":                         "add 1 Milk Duds 5oz",
		"add milk":                              "add 1 of 3?",
		"add a gallon of whole milk":            "add 1 Whole Milk 1 Gal",
		"add half gallon whole milk":            "add 1 Whole Milk Half Gallon",
		"add mac and cheese":                    "add 1 Mac & Cheese",
		"add mac and cheese and 2 dr pepper":    "add 1 Mac & Cheese; add 2 Dr Pepper 20oz",
		"2 dr pepper, a red bull and milk duds": "find 2 Dr Pepper 20oz; find 1 Red Bull 8.4oz; find 1 Milk Duds 5oz",
		"I need:\n- 2 dr pepper\n- 1 red bull":  "add 2 Dr Pepper 20oz; add 1 Red Bull 8.4oz",
		"add dr pepper, 20oz":                   "add 1 Dr Pepper 20oz",
		"add unicorn steaks":                    "add nothing",
		"soda":                                  "find 1 of 6?",
		"How does pickup work?":                 "howto",
		"When do I pay?":                        "pay",
		"can i pay with a card":                 "pay",
		"do you take ebt":                       "pay",
		"are you open now?":                     "hours",
		"what time do you close":                "hours",
		"where are you located":                 "where",
		"where do i pick up":                    "where",
		"where is my order":                     "status",
		"cancel my order":                       "status",
		"checkout":                              "checkout",
		"I'd like to check out please":          "checkout",
		"place my order":                        "checkout",
		"that's all":                            "checkout",
		"what's in my cart?":                    "cart",
		"show me my cart":                       "cart",
		"empty my cart":                         "empty",
		"hello":                                 "help",
		"":                                      "help",
		"how do I order?":                       "howto",
		"order":                                 "howto",
		"order dr pepper for pickup":            "add 1 Dr Pepper 20oz",
		"add 500 dr pepper":                     "add 101 Dr Pepper 20oz",
		"show me chips":                         "find 1 of 2?",
	} {
		if got := describe(c, Read(text, c, Talk{}, nil)); got != want {
			t.Errorf("%q: %s; want %s", text, got, want)
		}
	}
	for _, id := range Read("order coke 2 liter", c, Talk{}, nil).Items[0].Instead {
		if p, _ := c.Product(id); beer(p) || !p.Ready {
			t.Errorf("suggested %s", p.Name)
		}
	}
}

func TestReadCart(t *testing.T) {
	c := NewCatalog(shop(), beer)
	inCart := map[int]int{1: 2, 101: 1, 999999: 1}
	for text, want := range map[string]string{
		"remove coke":                       "remove 0 Coke Classic 20 Oz",
		"remove one coke":                   "remove 1 Coke Classic 20 Oz",
		"take the dr pepper out":            "remove 0 Dr Pepper 20oz",
		"take the dr pepper out of my cart": "remove 0 Dr Pepper 20oz",
		"remove dr pepper from my cart":     "remove 0 Dr Pepper 20oz",
		"change coke to 5":                  "set 5 Coke Classic 20 Oz",
		"remove doritos":                    "remove nothing",
		"remove 20oz soda":                  "remove 0 of 2?",
	} {
		got := describe(c, Read(text, c, Talk{}, inCart))
		if got != want {
			t.Errorf("%q: %s; want %s", text, got, want)
		}
	}
	talk := Talk{Last: 101}
	for text, want := range map[string]string{
		"make it 3":     "set 3 Dr Pepper 20oz",
		"make that two": "set 2 Dr Pepper 20oz",
		"one more":      "add 1 Dr Pepper 20oz",
		"add 2 more":    "add 2 Dr Pepper 20oz",
		"another one":   "add 1 Dr Pepper 20oz",
		"remove it":     "remove 0 Dr Pepper 20oz",
		"take it off":   "remove 0 Dr Pepper 20oz",
		"add it":        "add 1 Dr Pepper 20oz",
	} {
		if got := describe(c, Read(text, c, talk, inCart)); got != want {
			t.Errorf("after Dr Pepper, %q: %s; want %s", text, got, want)
		}
	}
}

// The independent review of #1746 found each of these doing the wrong thing.
func TestReadNeverGuesses(t *testing.T) {
	var ps []Product
	for i, n := range []string{"Coke Classic 20 Oz", "Coke 12 Pack", "Snickers", "Skittles", "Hot Dog Buns", "Peanut Butter Cups",
		"Root Beer Float", "Sugar Free Red Bull 8.4oz", "Nilla Wafers", "Pepsi 12", "Snap Peas", "Onion", "Cheeseburger", "Smartfood No Salt"} {
		ps = append(ps, Product{ID: i + 1, Name: n, Category: "All", Ready: i != 0})
	}
	c := NewCatalog(ps, nil)
	for text, want := range map[string]string{
		"don't add coke":                        "refusal",
		"dont add it":                           "refusal",
		"do not add snickers":                   "refusal",
		"I don't want snickers":                 "refusal",
		"i want no snickers":                    "refusal",
		"i am allergic to snickers":             "refusal",
		"add cheeseburger, no onion":            "refusal",
		"never remove skittles":                 "refusal",
		"add smartfood no salt":                 "add 1 Smartfood No Salt",
		"no thanks":                             "dismiss",
		"add 3 coke":                            "add 3 of 2?", // only the 12 pack can be ordered
		"order coke classic 20oz":               "add 1 Coke Classic 20 Oz",
		"add hot dog":                           "add 1 of 1?",
		"add peanut butter":                     "add 1 of 1?",
		"add root beer":                         "add 1 of 1?",
		"add red bull":                          "add 1 of 1?",
		"add water":                             "add 1 of 1?",
		"add a 12 pack of pepsi":                "add nothing",
		"add skittles and remove snickers":      "add 1 Skittles; remove 0 Snickers",
		"remove snickers and add 2 skittles":    "remove 0 Snickers; add 2 Skittles",
		"take 2 snickers":                       "find 2 Snickers",
		"take the snickers out of my cart":      "remove 0 Snickers",
		"add 9223372036854775807 snickers":      "add 101 Snickers",
		"add 99999999999999999999 snickers":     "add 101 Snickers",
		"are snap peas in stock":                "find 1 Snap Peas",
		"add skittles then remove it":           "add 1 Skittles; remove 0 Skittles",
		"add snickers and change it to 3":       "add 1 Snickers; set 3 Snickers",
		"empty my cart and add 2 skittles":      "empty, then add 2 Skittles",
		"remove everything and add skittles":    "empty, then add 1 Skittles",
		"add skittles and checkout":             "add 1 Skittles, then checkout",
		"i don't want nuts and remove snickers": "onebyone",
		"no, add skittles":                      "add 1 Skittles",
		"no rush, add 2 skittles":               "add 2 Skittles",
		"no thanks, checkout":                   "checkout",
		"no that's all":                         "checkout",
		"no, thanks":                            "dismiss",
		"add snickers from the list":            "add 1 Snickers",
		"get 2 snickers from my list":           "add 2 Snickers",
		"order snickers from my list":           "add 1 Snickers",
		"get snickers out of my cart":           "remove 0 Snickers",
		"can you get snickers off my order":     "remove 0 Snickers",
		"i want snickers out of my cart":        "remove 0 Snickers",
		"remove all snickers":                   "remove 0 Snickers",
		"remove all of the snickers":            "remove 0 Snickers",
		"add 2 skittles and empty my cart":      "onebyone",
		"add skittles and make it 3":            "add 1 Skittles; set 3 Skittles",
		"why isn't my order ready":              "status",
		"i never got my order":                  "status",
		"can't i pay with a card":               "pay",
		"don't you have snickers":               "find 1 Snickers",
		"don't empty my cart":                   "refusal",
		"take 2 snickers to my cart":            "find 2 Snickers",
	} {
		if got := describe(c, Read(text, c, Talk{Last: 4}, map[int]int{1: 2, 3: 1})); got != want {
			t.Errorf("%q: %s; want %s", text, got, want)
		}
	}
	for _, text := range []string{"add 0 snickers", "add zero snickers", "add -3 snickers", "remove 0 snickers", "remove -1 snickers", "snickers x0"} {
		p := Read(text, c, Talk{}, map[int]int{3: 2})
		if len(p.Items) != 1 || p.Items[0].Verb != Find && !p.Items[0].NoCount {
			t.Errorf("%q would add: %+v", text, p)
		}
	}
	// Turning a suggestion down is not taking it.
	zero := NewCatalog([]Product{{ID: 1, Name: "Coke Zero 12 Oz", Ready: true}}, nil)
	for _, text := range []string{"no, the classic one", "the classic one", "no, regular", "the original"} {
		if p := Read(text, zero, Talk{Shown: []int{1}, Verb: Add, Quantity: 1}, nil); len(p.Items) > 0 && p.Items[0].Product != 0 {
			t.Errorf("%q took Coke Zero", text)
		}
	}
	if got := describe(zero, Read("the 12oz", zero, Talk{Shown: []int{1}, Verb: Add, Quantity: 1}, nil)); got != "add 1 Coke Zero 12 Oz" {
		t.Errorf("a size among the choices: %s", got)
	}
	// A size and nothing else names no product.
	drinks := NewCatalog([]Product{{ID: 1, Name: "Coffee", Variant: "Large", Category: "Coffee", Ready: true}, {ID: 2, Name: "Fries", Variant: "Large", Category: "Sides", Ready: true}}, nil)
	if p := Read("add the large", drinks, Talk{}, nil); p.Items[0].Product != 0 {
		t.Errorf("add the large: %+v", p)
	}
	// "Add 2" answers one product with a quantity, never the second of a list.
	if got := describe(c, Read("add 2", c, Talk{Shown: []int{3}, Verb: Add, Quantity: 1}, nil)); got != "add 2 Snickers" {
		t.Errorf("add 2 of one: %s", got)
	}
	if got := describe(c, Read("add 2", c, Talk{Shown: []int{3, 4}, Verb: Add, Quantity: 1}, nil)); strings.HasPrefix(got, "add 1 S") {
		t.Errorf("add 2 of two: %s", got)
	}
}

func TestReadChoice(t *testing.T) {
	c := NewCatalog(shop(), beer)
	doritos := Talk{Shown: []int{109, 108}, Quantity: 2, Verb: Add} // Cool Ranch, Nacho
	for text, want := range map[string]string{
		"the second one":       "add 2 Doritos Nacho Cheese 9.25 oz",
		"1":                    "add 2 Doritos Cool Ranch 9.25 oz",
		"2nd":                  "add 2 Doritos Nacho Cheese 9.25 oz",
		"number 2":             "add 2 Doritos Nacho Cheese 9.25 oz",
		"last one":             "add 2 Doritos Nacho Cheese 9.25 oz",
		"cool ranch":           "add 2 Doritos Cool Ranch 9.25 oz",
		"the nacho one please": "add 2 Doritos Nacho Cheese 9.25 oz",
		"no thanks":            "dismiss",
		"add red bull":         "add 1 Red Bull 8.4oz",
		"checkout":             "checkout",
		"yes":                  "find nothing", // two were offered
	} {
		if got := describe(c, Read(text, c, doritos, nil)); got != want {
			t.Errorf("choosing, %q: %s; want %s", text, got, want)
		}
	}
	one := Talk{Shown: []int{105}, Quantity: 1, Verb: Add}
	if got := describe(c, Read("Yes, please", c, one, nil)); got != "add 1 Milk Duds 5oz" {
		t.Errorf("yes to one: %s", got)
	}
	// Another store's product, sent by a tampered page, is not a choice.
	if got := describe(c, Read("the first one", c, Talk{Shown: []int{424242}, Quantity: 1}, nil)); strings.Contains(got, "add") {
		t.Errorf("a product not in the catalog: %s", got)
	}
}

// A store with thousands of products answers well inside the two-second
// target, in time and whatever is typed.
func TestReadIsQuick(t *testing.T) {
	var ps []Product
	for i := range 10000 {
		ps = append(ps, Product{ID: i + 1, Name: fmt.Sprintf("Imported item number %d deluxe 12 oz", i), Category: "Grocery", Ready: i%2 == 0})
	}
	ps = append(ps, Product{ID: 20000, Name: "Coke Classic 20 Oz", Ready: true})
	start := time.Now()
	c := NewCatalog(ps, nil)
	got := describe(c, Read("order coke clasic 20oz", c, Talk{}, nil))
	if took := time.Since(start); got != "add 1 Coke Classic 20 Oz" || took > 5*time.Second {
		t.Errorf("10,000 products: %s in %v", got, took)
	}
}

// Whatever is typed, reading it stays quick: the longest text the endpoint
// takes, against a big store.
func TestReadWorstCase(t *testing.T) {
	ps := make([]Product, 5000)
	for i := range ps {
		ps[i] = Product{ID: i + 1, Name: fmt.Sprintf("Peppermint chocolate caramel bar number %d", i), Category: "Candy", Ready: true}
	}
	c := NewCatalog(ps, nil)
	for _, unit := range []string{"a ", "aum ", "and ", " and x", "x2 ", "pepermint ", "1 ", ",", "\n- z", "please ", "½", "add ", "chocolat and "} {
		text := strings.Repeat(unit, MaxText)[:MaxText]
		start := time.Now()
		Read(text, c, Talk{Shown: []int{1, 2}, Last: 1}, map[int]int{1: 1})
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%q repeated took %v", unit, took)
		} else {
			t.Logf("%q: %v", unit, took)
		}
	}
}

func FuzzRead(f *testing.F) {
	c := NewCatalog(shop(), beer)
	for _, s := range []string{"order coke", "2 x", "x 2", "½ gal", "1/2", "a a a", "the", "-", "add  , and and"} {
		f.Add(s, 101, 2)
	}
	f.Fuzz(func(t *testing.T, s string, id, qty int) {
		p := Read(s, c, Talk{Shown: []int{id, 1}, Quantity: qty, Last: id, Verb: Verb(s)}, map[int]int{id: 1})
		if len(p.Items) > maxItems {
			t.Fatalf("%d items", len(p.Items))
		}
		for _, it := range p.Items {
			if _, ok := c.Product(it.Product); it.Product != 0 && !ok || it.Quantity < 0 || it.Quantity > maxEach+1 {
				t.Fatalf("%q: %+v", s, it)
			}
		}
	})
}
