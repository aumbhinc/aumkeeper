package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/repository"
)

func TestApplyProblems(t *testing.T) {
	ok := applyForm{FirstName: "Ana", Phone: "555-010-0100"}
	if p := applyProblems(ok, nil); len(p) != 0 {
		t.Fatalf("a name and a phone number should be enough: %+v", p)
	}
	if p := applyProblems(applyForm{FirstName: "Ana", Email: "ana@example.test", Position: "Cook", Experience: "Two years\nat a diner"}, []string{"Cashier", "Cook"}); len(p) != 0 {
		t.Fatalf("valid application refused: %+v", p)
	}
	for name, tc := range map[string]struct {
		form  applyForm
		jobs  []string
		field string
	}{
		"no name":         {applyForm{Phone: "555-010-0100"}, nil, "first_name"},
		"no contact":      {applyForm{FirstName: "Ana"}, nil, "phone"},
		"bad phone":       {applyForm{FirstName: "Ana", Phone: "12"}, nil, "phone"},
		"bad email":       {applyForm{FirstName: "Ana", Email: "ana@"}, nil, "email"},
		"email, no dot":   {applyForm{FirstName: "Ana", Email: "ana@home"}, nil, "email"},
		"no job chosen":   {applyForm{FirstName: "Ana", Phone: "555-010-0100"}, []string{"Cook"}, "position"},
		"job not offered": {applyForm{FirstName: "Ana", Phone: "555-010-0100", Position: "Owner"}, []string{"Cook"}, "position"},
		"name breaks":     {applyForm{FirstName: "Ana\nBcc: x", Phone: "555-010-0100"}, nil, "first_name"},
		"null byte":       {applyForm{FirstName: "Ana", Phone: "555-010-0100", Experience: "a\x00b"}, nil, "experience"},
		"too long":        {applyForm{FirstName: "Ana", Phone: "555-010-0100", Experience: strings.Repeat("a", 2001)}, nil, "experience"},
	} {
		p := applyProblems(tc.form, tc.jobs)
		if len(p) != 1 || p[0].Field != tc.field {
			t.Errorf("%s: got %+v, want one problem with %s", name, p, tc.field)
		}
	}
}

func TestJobList(t *testing.T) {
	got := jobList("Cashier\r\n\n  Line   cook \ncashier\n")
	if len(got) != 2 || got[0] != "Cashier" || got[1] != "Line cook" {
		t.Fatalf("jobs = %q", got)
	}
}

func TestHiringCode(t *testing.T) {
	a, b := newHiringCode(), newHiringCode()
	if len(a) != 16 || a == b || a != strings.ToLower(a) {
		t.Fatalf("codes %q and %q", a, b)
	}
}

func TestApplyPage(t *testing.T) {
	show := func(v applyView) string {
		t.Helper()
		var b bytes.Buffer
		if err := commercePages.ExecuteTemplate(&b, "apply.html", v); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	page := repository.HiringPage{BusinessName: "Corner <Store>", Code: "abc", Open: true}
	form := show(applyView{Page: page, Jobs: []string{"Cook"}, Token: "tok", Form: applyForm{FirstName: `"><script>`, Position: "Cook"}})
	for _, want := range []string{`action="/apply/abc"`, `value="tok"`, `<option value="Cook" selected>`, "Corner &lt;Store&gt;"} {
		if !strings.Contains(form, want) {
			t.Errorf("form missing %q", want)
		}
	}
	if strings.Contains(form, `"><script>`) {
		t.Error("what was typed isn't escaped")
	}
	page.Open = false
	if closed := show(applyView{Page: page}); strings.Contains(closed, "<form") || !strings.Contains(closed, "Not hiring right now") {
		t.Error("a closed page still shows the form")
	}
}
