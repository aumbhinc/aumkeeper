package assistant

import (
	"slices"
	"strings"
	"testing"
)

// The gate must catch what it is for: these cases would pass silently if
// a rule were dropped.

func TestActionFieldRules(t *testing.T) {
	m := coverageManifest{Version: 1, Jobs: map[string]string{"sales": "", "platform-admin": ""}}
	services := map[string]bool{"services.OrderService": true, "services.AdminService": true}
	ok := coverageAction{Key: "POST /addorder", Surface: "form", Route: "/addorder", Job: "sales", Service: "services.OrderService",
		Tool: "record_sale", Permission: "member", Autonomy: "draft-approve", Status: "supported"}
	if errs := actionFieldErrors(m, ok, services); len(errs) != 0 {
		t.Fatalf("valid entry rejected: %v", errs)
	}
	cases := []struct {
		name   string
		change func(*coverageAction)
		want   string
	}{
		{"unknown tool", func(a *coverageAction) { a.Tool = "refund_order" }, "does not exist"},
		{"supported without tool", func(a *coverageAction) { a.Tool = ""; a.Autonomy = "none" }, "supported needs a tool"},
		{"tool on blocked action", func(a *coverageAction) { a.Status = "blocked:no-typed-tool" }, "names tool"},
		{"autonomy without tool", func(a *coverageAction) { a.Tool = ""; a.Status = "blocked:x" }, "autonomy \"draft-approve\" without a tool"},
		{"autonomy above the tool", func(a *coverageAction) { a.Tool = "gross_profit" }, "but tool gross_profit"},
		{"bad status", func(a *coverageAction) { a.Status = "todo" }, "status \"todo\""},
		{"bad exception", func(a *coverageAction) { a.Tool, a.Autonomy, a.Status = "", "none", "exception:later" }, "status"},
		{"unknown service", func(a *coverageAction) { a.Service = "services.Imaginary" }, "is not a type"},
		{"unknown job", func(a *coverageAction) { a.Job = "misc" }, "job"},
		{"unknown permission", func(a *coverageAction) { a.Permission = "anyone" }, "permission"},
		{"admin route given to tenant AI", func(a *coverageAction) {
			a.Key, a.Route, a.Service = "POST /admin/billing/orders/{}/activate", "/admin/billing/", "services.AdminService"
		}, "platform admin"},
		{"platform admin with a tool", func(a *coverageAction) {
			a.Job, a.Permission, a.Service = "platform-admin", "platform-admin", "services.AdminService"
		}, "platform admin"},
	}
	for _, tc := range cases {
		a := ok
		tc.change(&a)
		errs := actionFieldErrors(m, a, services)
		if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, tc.want) }) {
			t.Errorf("%s: want an error containing %q, got %v", tc.name, tc.want, errs)
		}
	}
}

func TestFormActionsFindsEveryForm(t *testing.T) {
	src := `<!-- <form method="post" action="/commented"> -->
<form method="POST" action="/orders/{{ .ID }}/status?x=1#top"><button formaction="/orders/{{ .ID }}/void">Void</button></form>
<form action="/search"></form>
<form method="dialog"></form>
<form id="edit" method="post" action="{{ if .EditID }}/shifts/{{ .EditID }}/edit{{ else }}/shifts{{ end }}"></form>
<form method="post"
  class="x"></form>
<form method="post" action="{{ .Action }}"></form>
<form method="post" action="/a{{ if gt .N 1 }}?next=2{{ end }}" data-x="{{ printf "%d>" .N }}"></form>`
	var got []string
	for _, f := range formActions(t, "x.html", src) {
		got = append(got, f.Key)
	}
	want := []string{
		"POST /orders/{}/status",
		"POST /orders/{}/void",
		"GET /search",
		"POST /shifts/{}/edit",
		"POST /shifts",
		"POST <self> x.html#1",
		"POST <dynamic> x.html#2",
		"POST /a",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestFetchActionsFindsWrites(t *testing.T) {
	src := `fetch("/lookup?code=" + c);
fetch("/addorder/tax", { method: "POST" });
fetch('/drafts/' + id + action, {
  method: 'POST' });
fetch(endpoint, {method: "DELETE"});
fetch("/myday", { method: "HEAD" });
fetch(path, { method, credentials: "same-origin" });`
	var got []string
	for _, f := range fetchActions("x.js", src) {
		got = append(got, f.Key)
	}
	want := []string{"POST /addorder/tax", "POST /drafts/{}", "DELETE <dynamic> x.js#fetch(endpoint)", "POST <dynamic> x.js#fetch(path)"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
