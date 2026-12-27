package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestHistoryShowsBusinessTime (#1451): the server runs in UTC, where a
// shop's evening in Chicago is already the next day. Stock and price
// history, and the day a customer was added, show the shop's own time.
func TestHistoryShowsBusinessTime(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	// Match production without changing time.Local under pgx goroutines.
	if os.Getenv("TZ") != "UTC" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHistoryShowsBusinessTime$", "-test.v")
		cmd.Env = append(os.Environ(), "TZ=UTC")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("history test in UTC: %v\n%s", err, out)
		}
		return
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_history_time")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	// 7:17 PM on Dec 9 in Chicago; 1:17 AM on Dec 10 in UTC.
	evening := time.Date(2026, 12, 10, 1, 17, 0, 0, time.UTC)
	var ws, product int
	if err := pool.QueryRow(ctx, `
		SELECT p.workspace_id, p.id FROM products p JOIN stock_movements m ON m.product_id = p.id
		JOIN workspace_members w ON w.workspace_id = p.workspace_id JOIN sessions s ON s.user_id = w.user_id
		WHERE w.role = 'owner' GROUP BY 1, 2 ORDER BY p.workspace_id, p.id LIMIT 1`).Scan(&ws, &product); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`UPDATE workspaces SET time_zone = 'America/Chicago' WHERE id = $2 AND $1::timestamptz IS NOT NULL`,
		`UPDATE stock_movements SET created_at = $1 WHERE workspace_id = $2`,
		`INSERT INTO product_events (workspace_id, product_id, summary, user_email, created_at) SELECT $2, id, 'Price changed for the test', '', $1 FROM products WHERE workspace_id = $2`,
		`UPDATE customers SET created_at = $1 WHERE workspace_id = $2`,
	} {
		if _, err := pool.Exec(ctx, sql, evening, ws); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	srv := httptest.NewServer(secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true))
	defer srv.Close()
	page := func(path string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: sessions["owner"]})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d %v", path, res.StatusCode, err)
		}
		return string(body)
	}
	for _, tc := range []struct{ path, want, wrong string }{
		{"/products/" + itoa(product), "Dec 9, 7:17 PM", "Dec 10, 1:17 AM"},
		{"/customers", "Dec 9, 2026", "Dec 10, 2026"},
	} {
		body := page(tc.path)
		if !strings.Contains(body, tc.want) || strings.Contains(body, tc.wrong) {
			t.Errorf("%s: shows %q: %v, shows %q: %v; want only the first", tc.path,
				tc.want, strings.Contains(body, tc.want), tc.wrong, strings.Contains(body, tc.wrong))
		}
	}
	if n := strings.Count(page("/products/"+itoa(product)), "Dec 9, 7:17 PM"); n < 2 {
		t.Errorf("product page shows the business's time %d times, want the stock change and the price change", n)
	}
}
