package export

import (
	"strings"
	"testing"
)

func TestListWriter(t *testing.T) {
	var b strings.Builder
	l := NewListWriter(&b)
	if l.Row([]string{"x"}) == nil || l.Close() == nil {
		t.Error("a list without column names was accepted")
	}
	if err := l.File("customers", []string{"name", "balance"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Row([]string{"=HYPERLINK(1)", "-12.00"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Row([]string{"Café, Rosa", ""}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	// Excel needs the byte order mark for "Café"; a formula is only text, and
	// a refund stays a number.
	if want := "\uFEFFname,balance\n'=HYPERLINK(1),-12.00\n\"Café, Rosa\",\n"; b.String() != want {
		t.Errorf("got %q, want %q", b.String(), want)
	}
	if l.File("orders", nil) == nil {
		t.Error("a second kind of record was written into the same list")
	}
}
