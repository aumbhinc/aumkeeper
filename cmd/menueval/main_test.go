package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/domain"
)

func TestGrade(t *testing.T) {
	s := grade([]string{"Tea || 2.50", "Soup | Large | 6.00", "Rice", "Cake || 4.00", "Pie || 5.00"}, domain.MenuDraft{Items: []domain.MenuItem{
		{Name: "tea", Price: "2.50"}, {Name: "Soup", Variants: []domain.MenuVariant{{Name: "large", Price: "9.00"}}},
		{Name: "Rice", Price: "1.00"}, {Name: "Cake"}, {Name: "Lobster"}}})
	if s.Want != 5 || s.Found != 4 || s.Prices != 4 || s.PriceRight != 1 || s.PriceBlank != 1 || len(s.Wrong) != 2 || len(s.Missed) != 1 || len(s.Extra) != 1 {
		t.Errorf("%+v", s)
	}
}

// The whole run, with the provider's answer scripted.
func TestRunReportsTimeAndCost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "m", "type": "message", "role": "assistant", "model": "m", "stop_reason": "end_turn",
			"usage":   map[string]int{"input_tokens": 3000, "output_tokens": 1000},
			"content": []any{map[string]string{"type": "text", "text": `{"currency":"$","has_choices":false,"items":[{"name":"Masala Chai","category":"Drinks","price":"2.75","description":"","variants":[]}]}`}}})
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	for _, file := range []string{"testdata/sample-pdf.json", "testdata/sample-photo.json"} {
		var out bytes.Buffer
		if err := run(&out, file, "k", "m", aispend.Prices{"m": {InCentsPerMTok: 100, OutCentsPerMTok: 500}}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"3000 in, 1000 out", "$0.0080", "1 of 17 found, 0 not on the menu", "1 of 17 right"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s doesn't say %q:\n%s", file, want, out.String())
			}
		}
	}
}
