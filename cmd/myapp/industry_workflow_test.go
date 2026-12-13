package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/render"
)

func TestIndustryWorkflowClickCounts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_industry_clicks")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	for _, tc := range []struct {
		method, path, origin string
		status               int
	}{
		{http.MethodGet, "/for/convenience-stores", "", http.StatusOK},
		{http.MethodPost, "/for/convenience-stores/workflow-click/demo", "https://app.test", http.StatusNoContent},
		{http.MethodPost, "/for/convenience-stores/workflow-click/demo", "https://app.test", http.StatusNoContent},
		{http.MethodPost, "/for/convenience-stores/workflow-click/tool", "https://app.test", http.StatusNoContent},
		{http.MethodPost, "/for/grocery-stores/workflow-click/tool", "https://app.test", http.StatusNoContent},
		{http.MethodPost, "/for/grocery-stores/workflow-click/demo", "https://elsewhere.test", http.StatusForbidden},
		{http.MethodPost, "/for/grocery-stores/workflow-click/other", "https://app.test", http.StatusNotFound},
		{http.MethodPost, "/for/liquor-stores/workflow-click/demo", "https://app.test", http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, "https://app.test"+tc.path, strings.NewReader("ignored=synthetic-input"))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s %s: status %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
	}
	rows, err := pool.Query(ctx, `SELECT industry, action, SUM(clicks) FROM public_industry_workflow_counts GROUP BY industry, action`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := make(map[string]int64)
	for rows.Next() {
		var industry, action string
		var count int64
		if err := rows.Scan(&industry, &action, &count); err != nil {
			t.Fatal(err)
		}
		counts[industry+"/"+action] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"convenience-stores/demo": 2, "convenience-stores/tool": 1, "grocery-stores/tool": 1}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("aggregate clicks = %v, want %v", counts, want)
	}
}
