package prospectimport

import (
	"os"
	"strings"
	"testing"
)

func syntheticRaw(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/synthetic-market.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseSyntheticDraft(t *testing.T) {
	d, err := Parse(syntheticRaw(t))
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Example Corner Market" || len(d.Menu) != 6 || d.TimeZone != "America/Chicago" {
		t.Fatalf("parsed %+v", d)
	}
	for _, it := range d.Menu {
		if !strings.HasPrefix(it.Source, "https://example.com/") {
			t.Errorf("fixture is not synthetic: %s", it.Source)
		}
	}
}

func TestParseRefusesBadDrafts(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":         "  ",
		"not json":      "{",
		"unknown field": `{"Name":"a","Address":"b","Menu":[],"Prices":1}`,
		"two drafts":    `{"Name":"a","Address":"b"}{"Name":"c","Address":"d"}`,
		"stray brace":   `{"Name":"a","Address":"b"}}`,
		"stray bracket": `{"Name":"a","Address":"b"}]`,
		"trailing text": `{"Name":"a","Address":"b"} x`,
		"no address":    `{"Name":"a"}`,
		"bad source":    `{"Name":"a","Address":"b","Menu":[{"Name":"x","Category":"y","Source":"http://example.com"}]}`,
		"too big":       `{"Name":"` + strings.Repeat("a", MaxDraftBytes) + `","Address":"b"}`,
	} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestIdentity(t *testing.T) {
	a := IdentityOf("Example Corner Market", "100 Example Street, Springfield")
	if a != IdentityOf("  example corner   MARKET ", "100 Example Street Springfield.") {
		t.Error("same business and location, typed differently, should match")
	}
	if a == IdentityOf("Example Corner Market", "200 Other Street, Springfield") {
		t.Error("another location of the same name must differ")
	}
	if a == IdentityOf("Example Corner Market 2", "100 Example Street, Springfield") {
		t.Error("another business at the same address must differ")
	}
	if IdentityOf("ab", "c") == IdentityOf("a", "bc") {
		t.Error("name and address must not run together")
	}
}

func TestNameToken(t *testing.T) {
	for name, want := range map[string]string{
		"Example Corner Market": "example", "Dash-In #2": "dash", "Café 12345": "12345", "…": "",
	} {
		if got := NameToken(name); got != want {
			t.Errorf("%q: %q want %q", name, got, want)
		}
	}
}
