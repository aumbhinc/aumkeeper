package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/domain"
)

const menuText = "Chicken\nTwo-piece chicken\nChicken Meals\n2pc, 3pc or 4pc\nSides\nMac-N-Cheese $3.49\nCreamy pasta, made daily.\nFries $2.99\n390 calories. Contains wheat."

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
	raw := `{"currency":"$","items":[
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
	if notes := strings.Join(d.Notes, "|"); !strings.Contains(notes, "2 items or sizes") || !strings.Contains(notes, "1 price couldn't") || !strings.Contains(notes, "nutrition or allergens") {
		t.Errorf("what was left out isn't said: %q", notes)
	}
	// Without the owner's word that they may use it, no wording is kept.
	if d := checkMenu(t, raw, domain.MenuSource{Text: menuText}); d.Items[1].Description != "" {
		t.Error("a description was kept without permission")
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
		"California roll with calamari": false, "Slow cooked, contained heat": false, "Served with fries": false,
		"450 cal": true, "Gluten-free bun": true, "Contains: milk, eggs": true, "12g protein": true, "Allergen: soy": true, "May contain nuts": true,
	} {
		if dietary.MatchString(s) != want {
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
