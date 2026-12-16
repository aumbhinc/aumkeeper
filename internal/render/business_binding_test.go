package render

import (
	"strings"
	"testing"
)

// POST forms get the binding right after their opening tag, whatever the
// quoting, case or line breaks; GET forms and form markup inside scripts
// are left alone.
func TestBindForms(t *testing.T) {
	page := `<form method="get" action="/search"></form>
<form
    id="new"
    action="/addcustomer"
    method="POST"
    novalidate><input name="firstName"></form>
<FORM METHOD=post action='/ledger'></FORM>
<script>const html = "<form method=\"post\" action=\"/x\">";</script>
<form action="/upload" method='post' enctype="multipart/form-data"></form>`
	got := string(BindForms([]byte(page), "12"))
	field := `<input type="hidden" name="_business" value="12">`
	if n := strings.Count(got, field); n != 3 {
		t.Fatalf("%d bound forms, want 3:\n%s", n, got)
	}
	for _, want := range []string{
		"novalidate>" + field + `<input name="firstName">`,
		`<FORM METHOD=post action='/ledger'>` + field,
		`enctype="multipart/form-data">` + field,
		`<script>const html = "<form method=\"post\" action=\"/x\">";</script>`,
		`<form method="get" action="/search"></form>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if string(BindForms([]byte(page), "")) != page {
		t.Error("an empty business must leave the page unchanged")
	}
	if strings.Contains(string(BindForms([]byte(`<form method="post">`), `"><x`)), `"><x`) {
		t.Error("the business value must be escaped")
	}
}
