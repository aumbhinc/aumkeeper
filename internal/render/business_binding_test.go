package render

import (
	"bytes"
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

// Edge cases of the byte scan: script tags in any case, a script that
// never closes, tag names that only start with "form" or "script", and a
// form tag split across lines.
func TestBindFormsScanEdges(t *testing.T) {
	field := `<input type="hidden" name="_business" value="7">`
	cases := []struct{ in, want string }{
		{`<SCRIPT type="x">"<form method=post>"</Script><form method=post>`,
			`<SCRIPT type="x">"<form method=post>"</Script><form method=post>` + field},
		{`<form method=post><script>"<form method=post>`,
			`<form method=post>` + field + `<script>"<form method=post>`},
		{`<formula method=post><scripts><form method=post>`,
			`<formula method=post><scripts><form method=post>` + field},
		{"<form\nmethod=post\n>", "<form\nmethod=post\n>" + field},
		{`<form method=post`, `<form method=post`},
		{`a < b <form method="dialog"><form method="post">`, `a < b <form method="dialog"><form method="post">` + field},
		{`<script>"</scripts><form method=post>"</script><form method=post>`,
			`<script>"</scripts><form method=post>"</script><form method=post>` + field},
		{`<script>x</script foo><form method=post>`, `<script>x</script foo><form method=post>` + field},
		{`<`, `<`},
		{``, ``},
	}
	for _, c := range cases {
		if got := string(BindForms([]byte(c.in), "7")); got != c.want {
			t.Errorf("BindForms(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func BenchmarkBindForms(b *testing.B) {
	row := []byte(`<tr><td>Task</td><td><form method="post" action="/tasks/1/done"><button>Done</button></form>` +
		`<form method="get" action="/tasks/1"><button>Open</button></form></td></tr>` + "\n")
	page := append([]byte(`<html><body><script>var x = "<form method=post>";</script><table>`), bytes.Repeat(row, 100000)...)
	page = append(page, []byte(`</table></body></html>`)...)
	b.SetBytes(int64(len(page)))
	for b.Loop() {
		BindForms(page, "12")
	}
}

// A large page binds every POST form once and leaves GET forms alone.
func TestBindFormsLargePage(t *testing.T) {
	row := `<tr><td><FORM Method = 'Post' action="/t/1"><button>Done</button></form><form method="get"></form></td></tr>`
	page := strings.Repeat(row, 5000)
	got := string(BindForms([]byte(page), "3"))
	if n := strings.Count(got, `name="_business" value="3"`); n != 5000 {
		t.Fatalf("%d bound forms, want 5000", n)
	}
	if strings.Contains(got, `method="get"><input`) {
		t.Fatal("a GET form was bound")
	}
}
