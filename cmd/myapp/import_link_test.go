package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner finds the product import from the Products page, on an empty
// catalog and a stocked one. Staff can't import, so they aren't sent to a
// page that refuses them (#627).
func TestProductsPageLinksToImport(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "import_link")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	acct := newAccount(t, ctx, pool, "import-link@example.com")
	token := strings.Repeat("i", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	c := shopClient{t: t, app: app, token: token}
	const link = `href="/products/import"`

	if n := strings.Count(c.page("/products"), link); n != 2 {
		t.Errorf("empty catalog, owner: %d import links, want 2 (heading and empty state)", n)
	}
	if _, err := repository.NewProductRepository(repository.New(pool)).Create(ctx, domain.Product{
		WorkspaceID: acct.Workspace.ID, Name: "Tea", SKU: "TEA-1", Unit: "each", Status: domain.ProductStatusActive,
	}, acct.User); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(c.page("/products"), link); n != 2 {
		t.Errorf("stocked catalog, owner: %d import links, want 2 (heading and phone row)", n)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'member' WHERE user_id = $1`, acct.User.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.page("/products"), link) {
		t.Error("a member is offered an import that only owners and administrators can run")
	}
}
