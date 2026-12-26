package handlers

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestParseHourlyCents(t *testing.T) {
	for in, want := range map[string]int64{"25": 2500, "22.5": 2250, "22.50": 2250, "$30": 3000, "1,000": 100000, "1": 100} {
		if got, ok := parseHourlyCents(in); !ok || got != want {
			t.Errorf("parseHourlyCents(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "0.99", "1000.01", "abc", "-5", "12.345", "12.", ".5", "1e3", "99999"} {
		if got, ok := parseHourlyCents(in); ok {
			t.Errorf("parseHourlyCents(%q) = %d, accepted", in, got)
		}
	}
}

func TestIntelligentBreakEvenRoundsUpInTenths(t *testing.T) {
	// $69.00 / $25.00 = 2.76 hours, shown as 2.8 (never understated).
	if e := intelligentBreakEven(2500); e == nil || e.HoursPerMonth != "2.8" || !strings.Contains(e.Basis, "$69.00") || !strings.Contains(e.Basis, "$25.00") {
		t.Fatalf("break-even at $25: %+v", e)
	}
	// $69.00 / $23.00 = exactly 3 hours.
	if e := intelligentBreakEven(2300); e == nil || e.HoursPerMonth != "3.0" {
		t.Fatalf("break-even at $23: %+v", e)
	}
	if e := intelligentBreakEven(0); e != nil {
		t.Fatalf("zero hourly gave %+v", e)
	}
}

func packageMux(t *testing.T) (*http.ServeMux, func(email, path string) (int, string)) {
	pool, _ := prospectPool(t)
	h := NewAdminProspectPackageHandler(pool, func(e string) bool { return e == prospectAdmin })
	mux := http.NewServeMux()
	mux.Handle("GET /admin/prospects/{id}/package", h)
	mux.Handle("POST /admin/prospects/{id}/package", h)
	return mux, func(email, path string) (int, string) {
		w := prospectDo(mux, email, "GET", path, nil)
		return w.Code, html.UnescapeString(w.Body.String())
	}
}

func TestProspectPackage(t *testing.T) {
	pool, ctx := prospectPool(t)
	_, get := packageMux(t)
	name := fmt.Sprintf("Package Test %d", time.Now().UnixNano())
	id, err := repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: name, Address: "1 Main St", Phone: "555-0100", Category: "Restaurant"})
	if err != nil {
		t.Fatal(err)
	}
	var claimed int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, industry, time_zone, unclaimed) VALUES ($1,'Retail','',false) RETURNING id`, name+" owned").Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE id = ANY($1)`, []int{id, claimed})
	})
	count := func(q string) int {
		var n int
		if err := pool.QueryRow(ctx, q, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	auditBefore := count(`SELECT count(*) FROM prospect_audit WHERE workspace_id=$1`)
	path := fmt.Sprintf("/admin/prospects/%d/package", id)

	code, body := get(prospectAdmin, path)
	if code != http.StatusOK {
		t.Fatalf("admin: %d", code)
	}
	subject, email := services.OwnerClaimEmail("[one-time link, created only when the claim email is sent]")
	for _, want := range []string{name, "1 Main St", "555-0100", "Restaurant",
		fmt.Sprintf("/admin/prospects/%d/preview", id), "Not yet: Opening hours", "Not yet: Items loaded",
		"Free: $0", "Intelligent: $69.00 a month", "Specialist: Coming soon",
		"Not estimated", "Not sent.", subject, email} {
		if !strings.Contains(body, want) {
			t.Errorf("package lacks %q", want)
		}
	}
	if strings.Contains(body, "hours a month</strong>") {
		t.Error("an estimate appeared without the owner's figure")
	}

	code, body = get(prospectAdmin, path+"?hourly=25")
	if code != http.StatusOK || !strings.Contains(body, "2.8 hours a month") || !strings.Contains(body, "$25.00 an hour (the owner's own figure") {
		t.Fatalf("with hourly=25: %d, estimate missing", code)
	}
	if _, body = get(prospectAdmin, path+"?hourly=lots"); !strings.Contains(body, `role="alert"`) || strings.Contains(body, "hours a month</strong>") {
		t.Error("bad hourly value was not refused")
	}

	for _, c := range []struct {
		who, path, why string
	}{
		{"owner-of-another-business@example.test", path, "non-admin"},
		{"", path, "no email"},
		{prospectAdmin, fmt.Sprintf("/admin/prospects/%d/package", claimed), "claimed business"},
		{prospectAdmin, "/admin/prospects/0/package", "zero id"},
		{prospectAdmin, "/admin/prospects/x/package", "bad id"},
	} {
		if code, _ := get(c.who, c.path); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", c.why, code)
		}
	}
	mux, _ := packageMux(t)
	if w := prospectDo(mux, prospectAdmin, "POST", path, url.Values{"hourly": {"25"}}); w.Code != http.StatusNotFound {
		t.Errorf("POST: %d, want 404", w.Code)
	}

	// The page only reads: no audit row, no claim, nothing published.
	if n := count(`SELECT count(*) FROM prospect_audit WHERE workspace_id=$1`); n != auditBefore {
		t.Errorf("audit rows %d -> %d", auditBefore, n)
	}
	if n := count(`SELECT count(*) FROM ownership_claims WHERE workspace_id=$1`); n != 0 {
		t.Errorf("%d claims created", n)
	}
	if n := count(`SELECT count(*) FROM storefronts WHERE workspace_id=$1 AND enabled`); n != 0 {
		t.Error("storefront enabled")
	}
}
