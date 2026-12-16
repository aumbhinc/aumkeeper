package prospectimport

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDelfinaCandidateFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/delfina.json")
	if err != nil {
		t.Fatal(err)
	}
	var draft Draft
	if err := json.Unmarshal(raw, &draft); err != nil {
		t.Fatal(err)
	}
	if err := draft.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(draft.Menu) != 18 {
		t.Fatalf("expected 18 candidate items, got %d", len(draft.Menu))
	}
	for _, item := range draft.Menu {
		if item.Name == "Orange juice" {
			if item.HistoricalPriceCents != nil {
				t.Fatal("unknown price was invented")
			}
			return
		}
	}
	t.Fatal("missing unpriced candidate")
}
