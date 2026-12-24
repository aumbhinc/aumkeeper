package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A newer count that matched writes no stock movement, but it still makes
// an older draft of the same product out of date (#1480).
func TestStockCountOlderDraftAfterMatchingCount(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_older_draft")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "older-draft-owner@example.test")
	ws := owner.Workspace.ID
	var apples int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, 'APP', 'Apples', 10) RETURNING id`,
		ws).Scan(&apples); err != nil {
		t.Fatal(err)
	}
	session := strings.Repeat("d", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(session), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false),
		cookies: map[string]string{"aumkeeper_session": session}}
	count := func(token string, n int) int {
		t.Helper()
		rec := b.do(http.MethodPost, "/products/counts", url.Values{"token": {token}, "count-" + strconv.Itoa(apples): {strconv.Itoa(n)}})
		id, err := strconv.Atoi(strings.TrimPrefix(rec.Header().Get("Location"), "/products/counts/"))
		if err != nil {
			t.Fatalf("save count: %d %v", rec.Code, err)
		}
		return id
	}
	post := func(id int) error { return repository.PostStockCount(ctx, pool, ws, id, nil, owner.User) }

	older, newer := count("older", 8), count("newer", 10)
	if err := post(newer); err != nil {
		t.Fatal(err)
	}
	var stale *repository.ErrCountStale
	if err := post(older); !errors.As(err, &stale) {
		t.Fatalf("posting the older draft: %v, want ErrCountStale", err)
	}
	var stock int
	if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, apples).Scan(&stock); err != nil || stock != 10 {
		t.Fatalf("stock %d (%v), want 10", stock, err)
	}

	// The other order is fine: an earlier count that matched does not
	// block a later one.
	first, later := count("first", 10), count("later", 9)
	if err := post(first); err != nil {
		t.Fatal(err)
	}
	if err := post(later); err != nil {
		t.Fatalf("posting the later count: %v", err)
	}
}
