package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/domain"
)

const menuText = "Chicken\nChicken Meals\n2pc, 3pc or 4pc\nSides\nMac-N-Cheese $3.49\nCreamy pasta, made daily.\nFries $2.99\n390 calories. Contains wheat."

func checkMenu(t *testing.T, raw string, src domain.MenuSource) domain.MenuDraft {
	t.Helper()
	d, err := CheckMenu([]byte(raw), src)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Whatever the model answers, only what the page says is kept.
func TestCheckMenuKeepsOnlyWhatThePageSays(t *testing.T) {
	raw := `{"currency":"$","has_choices":true,"items":[
		{"name":"Chicken Meals","category":"Chicken","price":"","description":"","variants":[{"name":"2 pc","price":""},{"name":"3 pc","price":"8.99"},{"name":"8 pc","price":""},{"name":"2 PC","price":""}]},
		{"name":"Mac-N-Cheese","category":"Best sellers","price":"3.49","description":"Creamy pasta, made daily.","variants":[]},
		{"name":"Fries","category":"Sides","price":"$2.99","description":"390 calories. Contains wheat.","variants":[]},
		{"name":"Lobster Roll","category":"Sides","price":"3.49","description":"","variants":[]}]}`
	d := checkMenu(t, raw, domain.MenuSource{Text: menuText, Descriptions: true})
	if len(d.Items) != 3 {
		t.Fatalf("items: %+v", d.Items)
	}
	meals, mac, fries := d.Items[0], d.Items[1], d.Items[2]
	if len(meals.Variants) != 2 || meals.Variants[0] != (domain.MenuVariant{Name: "2 pc"}) || meals.Variants[1] != (domain.MenuVariant{Name: "3 pc"}) {
		t.Errorf("an invented size or price was kept: %+v", meals.Variants)
	}
	if mac.Price != "3.49" || mac.Category != "" || mac.Description != "Creamy pasta, made daily." {
		t.Errorf("mac: %+v", mac)
	}
	if fries.Price != "2.99" || fries.Description != "" {
		t.Errorf("fries: %+v", fries)
	}
	notes := strings.Join(d.Notes, "|")
	for _, want := range []string{"Chicken Meals 8 pc, Lobster Roll", "Chicken Meals 2 PC", "couldn't match to the item: Chicken Meals 3 pc", "allergens: Fries", "extras or choices"} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes don't say %q: %q", want, notes)
		}
	}
	// Without the owner's word that they may use it, no wording is kept.
	if d := checkMenu(t, raw, domain.MenuSource{Text: menuText}); d.Items[1].Description != "" {
		t.Error("a description was kept without permission")
	}
}

// A price counts only beside its own item, and only when it is one.
func TestMenuPricesBelongToTheirItem(t *testing.T) {
	for _, c := range []struct{ name, page, item, size, price, want string }{
		{"own", "Burger $12.99 Fries $2.99", "Burger", "", "12.99", "12.99"},
		{"swapped", "Burger $12.99 Fries $2.99", "Burger", "", "2.99", ""},
		{"swapped back", "Burger $12.99 Fries $2.99", "Fries", "", "12.99", ""},
		{"calories", "Burger 540 calories $12.99 Fries $2.99", "Burger", "", "540", ""},
		{"calories alone", "Burger 540 calories Fries 300 cal", "Burger", "", "540", ""},
		{"decimal comma", "Burger 4,50 Fries 2,50", "Burger", "", "4,50", ""},
		{"thousands", "Burger $1,250.00 Fries $2", "Burger", "", "1,250.00", "1250.00"},
		{"bare figures", "Burger 12 Fries 3", "Burger", "", "12", "12.00"},
		{"count beside a marked price", "Burger 12 $9.50 Fries $3", "Burger", "", "12", ""},
		{"a phone number", "Burger 555-0100 Fries 3", "Burger", "", "555", ""},
		{"price first", "$12.99 Burger $2.99 Fries", "Burger", "", "12.99", "12.99"},
		{"price first, swapped", "$12.99 Burger $2.99 Fries", "Burger", "", "2.99", ""},
		{"size", "Burger S $5 L $8 Fries $3", "Burger", "L", "8", "8.00"},
		{"sizes swapped", "Burger S $5 L $8 Fries $3", "Burger", "S", "8", ""},
		{"another item's name inside", "Burger Meal $9 Fries $3 Burger $5", "Burger", "", "9", ""},
		{"menu link above", "Burger Fries\nBurger $5\nFries $3", "Burger", "", "5", "5.00"},
		{"sizes in a row", "Burger S L $12 $8 Fries $3", "Burger", "S", "12", "12.00"},
		{"sizes in a row, swapped", "Burger S L $12 $8 Fries $3", "Burger", "S", "8", ""},
		{"sizes in a heading", "S L\nBurger $5 $8\nFries $3 $4", "Burger", "L", "8", "8.00"},
		{"sizes in a heading, swapped", "S L\nBurger $5 $8\nFries $3 $4", "Burger", "L", "5", ""},
		{"an extra's price", "Burger $9 add cheese $0.75 Fries $3", "Burger", "", "0.75", ""},
		{"an offer", "Burger Save $2 now $9 Fries $3", "Burger", "", "9", "9.00"},
		{"an offer's saving", "Burger Save $2 now $9 Fries $3", "Burger", "", "2", ""},
		{"a range", "Burger $8 - $15 Fries $3", "Burger", "", "8", ""},
		{"a range's end", "Burger $8 to $15 Fries $3", "Burger", "", "15", ""},
		{"starting price", "Burger from $8 Fries $3", "Burger", "", "8", ""},
		{"one or the other", "Burger $12/$14 Fries $3", "Burger", "", "12", ""},
		{"two for, in words", "Burger two for $5 Fries $3", "Burger", "", "5", ""},
		{"two for, short", "Burger 2/$5 Fries $3", "Burger", "", "5", ""},
		{"a regular price", "Burger Reg. $12.99 Sale $9.99 Fries $3", "Burger", "", "12.99", ""},
		{"a sale price", "Burger Reg. $12.99 Sale $9.99 Fries $3", "Burger", "", "9.99", "9.99"},
		{"a size called Reg", "Burger Reg $5 L $7 Fries $3", "Burger", "L", "7", "7.00"},
		{"a was price", "Burger Was $12 Now $9 Fries $3", "Burger", "", "12", ""},
		{"a now price", "Burger Was $12 Now $9 Fries $3", "Burger", "", "9", "9.00"},
		{"two for one price", "Burger 2 for $5 Fries $3", "Burger", "", "5", ""},
		{"a surcharge", "Burger +$1 bacon $9 Fries $3", "Burger", "", "1", ""},
		{"a rating", "Burger 4.5 (120 reviews) $9 Fries $3", "Burger", "", "9", "9.00"},
		{"a decimal size", "Burger 16.9 oz $2.49 Fries $3", "Burger", "", "16.9", ""},
		{"a decimal size, right", "Burger 16.9 oz 2.49 Fries 3.00", "Burger", "", "2.49", "2.49"},
		{"split cents", "Burger $4 99 Fries $3", "Burger", "", "4", ""},
		{"spaced thousands", "Burger € 1 250 Fries € 3", "Burger", "", "1", ""},
		{"price then size", "Burger $5 S $8 L Fries $3", "Burger", "S", "5", "5.00"},
		{"price then size, shifted", "Burger $5 S $8 L Fries $3", "Burger", "S", "8", ""},
		{"heading in its own order", "L S\nBurger $8 $5\nFries $4 $3", "Burger", "S", "5", "5.00"},
		{"heading in its own order, swapped", "L S\nBurger $8 $5\nFries $4 $3", "Burger", "S", "8", ""},
		{"delivery over", "Free delivery over $20\nBurger beef patty $9\nFries crisp $3", "Burger", "", "9", "9.00"},
		{"delivery over, shifted", "Free delivery over $20\nBurger beef patty $9\nFries crisp $3", "Burger", "", "20", ""},
		{"a heading with a price", "Dinner for $20\nBurger beef patty $9\nFries crisp $3", "Burger", "", "9", "9.00"},
		{"calories after", "Burger $9 540 cal Fries $3", "Burger", "", "9", "9.00"},
		{"raised cents after a dot", "Burger $4 .99 Fries $3", "Burger", "", "4", ""},
		{"joined sizes", "Burger S$5 L$8 Fries $3", "Burger", "S", "5", "5.00"},
		{"an add button", "Burger Add\n$9\nFries Add\n$3", "Burger", "", "9", "9.00"},
		{"a price above", "Minimum order\n$15\nBurger\n$9\nFries\n$3", "Burger", "", "9", "9.00"},
		{"a price above, shifted", "Minimum order\n$15\nBurger\n$9\nFries\nsold out", "Burger", "", "15", ""},
		{"unclear order", "$9 Burger $3 Fries $2 delivery", "Burger", "", "3", ""},
		{"delivery on its own line", "$3 Burger\n$4 Fries\nDelivery $5", "Burger", "", "3", "3.00"},
		{"three decimals", "Burger €1.250 Fries €3", "Burger", "", "1.25", ""},
		{"delivery after the last", "$3 Burger $4 Fries Delivery $5", "Burger", "", "3", ""},
		{"delivery after the last, shifted", "$3 Burger $4 Fries Delivery $5", "Burger", "", "4", ""},
		{"Devanagari", "Burger रु. ४५० Fries रु. १५०", "Burger", "", "450", "450.00"},
		{"rupees", "Burger Rs. 450 Fries Rs. 150", "Burger", "", "450", "450.00"},
	} {
		sizes := `[]`
		own := c.price
		if c.size != "" {
			own, sizes = "", `[{"name":"S","price":"`+map[bool]string{true: c.price}[c.size == "S"]+`"},{"name":"L","price":"`+map[bool]string{true: c.price}[c.size == "L"]+`"}]`
		}
		items := `{"name":"Burger","category":"","price":"` + own + `","description":"","variants":` + sizes + `}`
		if c.item == "Fries" {
			items = `{"name":"Burger","category":"","price":"","description":"","variants":[]},{"name":"Fries","category":"","price":"` + c.price + `","description":"","variants":[]}`
		} else {
			items += `,{"name":"Fries","category":"","price":"","description":"","variants":[]}`
			if strings.Contains(c.page, "Burger Meal") {
				items += `,{"name":"Burger Meal","category":"","price":"","description":"","variants":[]}`
			}
		}
		d := checkMenu(t, `{"currency":"","items":[`+items+`]}`, domain.MenuSource{Text: c.page})
		got := ""
		for _, x := range d.Items {
			if x.Name == c.item {
				got = x.Price
				for _, v := range x.Variants {
					if v.Name == c.size {
						got = v.Price
					}
				}
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if want := map[string]string{"Devanagari": "रु", "three decimals": "€", "rupees": "RS"}[c.name]; want != "" && d.Currency != want {
			t.Errorf("%s: currency %q, want %q", c.name, d.Currency, want)
		}
		if c.want == "" && !strings.Contains(strings.Join(d.Notes, "|"), "Check the price") {
			t.Errorf("%s: no note says so: %q", c.name, d.Notes)
		}
	}
}

// The currency is the one printed beside the prices, wherever it stands.
func TestMenuCurrency(t *testing.T) {
	for _, c := range []struct{ page, model, want string }{
		{"Burger R$ 25.00", "R$", "R$"}, {"Burger R$25.00", "", "R$"}, {"Burger CA$ 25.00", "$", "CA$"},
		{"Burger $25.00 CAD", "CAD", "CAD"}, {"Burger $25.00 CAD", "", "CAD"}, {"Burger 25.00 €", "", "€"}, {"Burger 25.00 €", "$", "€"},
		{"Burger $25.00. All prices in CAD", "CAD", "CAD"}, {"Burger $25.00", "", "$"}, {"Burger $25.00", "USD", "USD"},
		{"Burger $25.00 Tea €3.00", "$", "$ + €"}, {"Burger Rs. 25.00", "NPR", "NPR"}, {"Burger 25.00", "€", "€"}, {"Burger 25.00", "", ""},
		{"Burger CAD $25.00", "$", "CAD"}, {"All prices in CAD\nBurger $25.00", "$", "CAD"}, {"Burger CAD$25.00", "$", "CAD"}, {"Burger A$25.00", "$", "A$"},
		{"In Canadian dollars. USD accepted at par.\nBurger $25.00", "CAD", "CAD OR USD"}, {"Burger $25.00 (18.00 USD)", "CAD", "USD + CAD"}, {"Burger 25.00 €", "GBP", "€ + GBP"},
		{"Burger NT$25.00", "$", "NT$"}, {"Burger S$25.00", "$", "S$"}, {"USD CAD EUR\nBurger $25.00", "$", "USD OR CAD"}, {"USD CAD EUR\nBurger $25.00", "USD", "USD"}, {"Prices in USD\nBurger $25.00", "$", "USD"},
	} {
		d := checkMenu(t, `{"currency":"`+c.model+`","items":[{"name":"Burger","category":"","price":"25.00","description":"","variants":[]}]}`, domain.MenuSource{Text: c.page})
		if d.Currency != c.want || d.Items[0].Price != "25.00" {
			t.Errorf("%q, model %q: currency %q, want %q; price %q", c.page, c.model, d.Currency, c.want, d.Items[0].Price)
		}
	}
}

// Accents written as one letter or two are the same.
func TestMenuAccents(t *testing.T) {
	d := checkMenu(t, `{"currency":"","items":[{"name":"Café crème","category":"","price":"4","description":"","variants":[]}]}`, domain.MenuSource{Text: "Cafe\u0301 cre\u0300me $4"})
	if d.Items[0].Price != "4.00" {
		t.Errorf("%+v", d.Items)
	}
}

// The page and answer that kept a CPU busy for minutes (review of f7ef8dad):
// long sizes that begin with the page's commonest word and never match.
func TestMenuChecksAreBounded(t *testing.T) {
	var sizes, page []string
	for n := range 25 {
		sizes = append(sizes, fmt.Sprintf("s%c", 'a'+n))
	}
	page = append(page, strings.Repeat("tea "+strings.Join(sizes, " ")+" $5\n", 55))
	for n := range 60 {
		long := strings.Repeat("a ", 20) + fmt.Sprintf("b%c%c", 'a'+n/26, 'a'+n%26)
		sizes = append(sizes, long)
		page = append(page, long+" $5\n")
	}
	text := strings.Join(page, "")
	text += strings.Repeat("a ", (MaxMenuText-len(text))/2)
	var variants []string
	for _, s := range sizes {
		variants = append(variants, `{"name":"`+s+`","price":"5"}`)
	}
	began := time.Now()
	_, _ = CheckMenu([]byte(`{"currency":"","items":[{"name":"tea","category":"","price":"","description":"","variants":[`+strings.Join(variants, ",")+`]}]}`), domain.MenuSource{Text: text})
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

// A page that repeats one item doesn't make the checks slow.
func TestMenuChecksStayFast(t *testing.T) {
	text := strings.Repeat("tea S L ", MaxMenuText/8)
	var items []string
	for n := range 400 {
		items = append(items, fmt.Sprintf(`{"name":"tea","category":"","price":"","description":"","variants":[{"name":"S","price":"%d"},{"name":"L","price":"%d"}]}`, n+1, n+2))
	}
	began := time.Now()
	if _, err := CheckMenu([]byte(`{"currency":"","items":[`+strings.Join(items, ",")+`]}`), domain.MenuSource{Text: text}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

func TestCheckMenuFromAPhoto(t *testing.T) {
	photo := domain.MenuSource{Photos: []domain.ProductImage{{}}}
	d := checkMenu(t, `{"currency":"","items":[{"name":"Tea","category":"","price":"market","description":"","variants":[]},{"name":"Soup","category":"","price":"0.00","description":"","variants":[]},{"name":"Rice","category":"","price":"4","description":"","variants":[]}]}`, photo)
	if d.Items[0].Price != "" || d.Items[1].Price != "" || d.Items[2].Price != "4.00" {
		t.Errorf("prices: %+v", d.Items)
	}
	for _, none := range []string{`{"currency":"","items":[]}`, `{"currency":"","items":[{"name":" ","category":"","price":"1","description":"","variants":[]}]}`} {
		if _, err := CheckMenu([]byte(none), photo); !errors.Is(err, ErrUnreadable) {
			t.Errorf("no items: %v", err)
		}
	}
	many := struct {
		Currency string           `json:"currency"`
		Items    []map[string]any `json:"items"`
	}{}
	for range maxMenuItems + 5 {
		many.Items = append(many.Items, map[string]any{"name": "Dish", "variants": []any{}})
	}
	raw, _ := json.Marshal(many)
	if d := checkMenu(t, string(raw), photo); len(d.Items) != maxMenuItems || !strings.Contains(strings.Join(d.Notes, ""), "first 400") {
		t.Errorf("%d items, %q", len(d.Items), d.Notes)
	}
}

func TestDietary(t *testing.T) {
	for s, want := range map[string]bool{
		"California roll with calamari": false, "Slow cooked, contained heat": false, "Served with fries": false, "Free refills all day": false, "Hand-breaded and spicy": false,
		"Contains peanuts and milk.": true, "Glutenfree bun": true, "Made without nuts": true, "No nuts, no dairy": true, "Non-dairy cheese": true, "GF option": true, "Nut‑free kitchen": true, "No waiting, made fresh": false,
		"Peanut-free kitchen": true, "Safe for celiacs": true, "Vegan and halal": true, "Free from nuts": true, "Low sodium": true, "Made in the same facility as wheat": true,
		"450 cal": true, "Gluten-free bun": true, "Contains: milk, eggs": true, "12g protein": true, "Allergen: soy": true, "May contain nuts": true,
	} {
		if isDietary(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
}

// A PDF goes to the model as a document and photos as images; a cut-off
// answer is never used.
func TestReadMenuRequest(t *testing.T) {
	stop, body := "end_turn", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "m", "type": "message", "role": "assistant", "model": "x", "stop_reason": stop,
			"usage":   map[string]int{"input_tokens": 1, "output_tokens": 1},
			"content": []any{map[string]string{"type": "text", "text": `{"currency":"","items":[{"name":"Tea","category":"","price":"2.50","description":"","variants":[]}]}`}}})
	}))
	defer srv.Close()
	c := &Claude{client: anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("k"), option.WithMaxRetries(0)), model: DefaultModel}
	d, err := c.ReadMenu(context.Background(), domain.MenuSource{PDF: []byte("%PDF-1.4")})
	if err != nil || len(d.Items) != 1 || !strings.Contains(body, `"application/pdf"`) || !strings.Contains(body, `"document"`) {
		t.Fatalf("%+v %v %s", d, err, body)
	}
	if _, err := c.ReadMenu(context.Background(), domain.MenuSource{Photos: []domain.ProductImage{{ContentType: "image/png"}, {ContentType: "image/png"}}}); err != nil || strings.Count(body, `"image/png"`) != 2 {
		t.Errorf("photos: %v", err)
	}
	stop = "max_tokens"
	if _, err := c.ReadMenu(context.Background(), domain.MenuSource{Text: "Tea 2.50"}); !errors.Is(err, ErrMenuTooLong) {
		t.Errorf("a cut-off answer: %v", err)
	}
}
