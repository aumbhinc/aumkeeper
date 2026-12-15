package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestDashboardSidebarFollowsRoles checks the dashboard's own menu offers
// Ledger and Reports only to people who may open them (issue 547): an
// owner sees both, a member sees neither but keeps the rest of the menu.
func TestDashboardSidebarFollowsRoles(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "dashboard_sidebar_roles")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	sidebar := func(role string) string {
		t.Helper()
		b := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: sessions[role]}}
		rec := b.do(http.MethodGet, "/dashboard", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s dashboard: status %d", role, rec.Code)
		}
		body := rec.Body.String()
		start, end := strings.Index(body, `<aside class="sidebar"`), strings.Index(body, `</aside>`)
		if start < 0 || end < start {
			t.Fatalf("%s dashboard has no sidebar", role)
		}
		return body[start:end]
	}
	owner, member := sidebar("owner"), sidebar("member")
	for _, link := range []string{`href="/ledger"`, `href="/executive"`} {
		if !strings.Contains(owner, link) {
			t.Errorf("owner's dashboard menu is missing %s", link)
		}
		if strings.Contains(member, link) {
			t.Errorf("member's dashboard menu offers %s, which answers 403 for members", link)
		}
	}
	if strings.Contains(member, `id="nav-finance"`) {
		t.Error("member's dashboard menu shows an empty Finance heading")
	}
	for _, link := range []string{`href="/products"`, `href="/orders"`, `href="/team"`} {
		if !strings.Contains(member, link) {
			t.Errorf("member's dashboard menu lost %s", link)
		}
	}
}
