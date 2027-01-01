package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// perfPages are the pages a busy owner opens all day (#67).
var perfPages = []string{
	"/dashboard", "/products", "/customers", "/orders", "/invoices", "/staffs", "/tasks",
	"/timeclock", "/timesheet", "/payroll", "/ledger", "/executive", "/executive/products", "/register-report", "/register-report/kept", "/register-report/summary?days=30", "/advice", "/brief", "/brief?span=month", "/team", "/billing",
	"/products/catalog", "/products/import", "/myday", "/data", "/data/import", "/products/counts/file",
}

// perfBudget is the issue's target: every page under 500 ms at p95.
const perfBudget = 500 * time.Millisecond

// TestBusyWorkspacePerformance seeds the busy workspace described in
// docs/performance-verification.md and measures every main page through
// the full app (real session, all middleware, real Postgres). Run with
// PERF=1; CI's "Performance" job does, and writes the results to the job
// summary. Over-budget pages fail the test: report them, don't raise the
// budget.
func TestBusyWorkspacePerformance(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" || os.Getenv("PERF") != "1" {
		t.Skip("set PERF=1 and TEST_DATABASE_URL to run the performance gate")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "perf_busy")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	owner := newAccount(t, ctx, pool, "busy@example.com")
	ws := owner.Workspace.ID
	other := newAccount(t, ctx, pool, "neighbor@example.com")
	if _, err := pool.Exec(ctx, `INSERT INTO customers (workspace_id, first_name, last_name, email) VALUES ($1, 'Neighbor', 'Only', 'neighbor-only@load.test')`, other.Workspace.ID); err != nil {
		t.Fatal(err)
	}

	seed, err := os.ReadFile("testdata/busy_workspace.sql")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for _, stmt := range strings.Split(string(seed), ";\n") {
		if strings.TrimSpace(stripComments(stmt)) == "" {
			continue
		}
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{ws}
		}
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	seedTook := time.Since(start)

	// A real session, as a signed-in owner would have.
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, sum[:], time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	get := func(path string) (int, int, time.Duration) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: token})
		rec := httptest.NewRecorder()
		t0 := time.Now()
		app.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Len(), time.Since(t0)
	}

	// Each page: one cold request, then 20 warm ones.
	const warm = 20
	type result struct {
		path              string
		status, bytes     int
		cold, p50, p95, m time.Duration
	}
	var results []result
	failed := false
	for _, path := range perfPages {
		code, size, cold := get(path)
		var times []time.Duration
		for i := 0; i < warm; i++ {
			c, _, d := get(path)
			if c != code {
				code = c
			}
			times = append(times, d)
		}
		r := result{path: path, status: code, bytes: size, cold: cold}
		r.p50, r.p95, r.m = percentile(times, 50), percentile(times, 95), percentile(times, 100)
		if code != http.StatusOK || r.p95 > perfBudget {
			failed = true
		}
		results = append(results, r)
	}
	// Tenant isolation under load: the neighbor's customer never appears.
	req := httptest.NewRequest(http.MethodGet, "/customers", nil)
	req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: token})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	leak := strings.Contains(rec.Body.String(), "neighbor-only@load.test")

	// Concurrency: 8 people clicking around at once for a few seconds.
	var mu sync.Mutex
	var concTimes []time.Duration
	errorsSeen := 0
	var wg sync.WaitGroup
	deadline := time.Now().Add(5 * time.Second)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; time.Now().Before(deadline); i++ {
				c, _, d := get(perfPages[(w+i)%len(perfPages)])
				mu.Lock()
				concTimes = append(concTimes, d)
				if c >= 500 {
					errorsSeen++
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()

	var b strings.Builder
	fmt.Fprintf(&b, "### Busy workspace performance (#67)\n\nSeeded in %s: 50 staff, 500 products, 1,000 customers, 5,000 orders (15,000 lines), 2,000 invoices, 1,000 payments, 10,000 tasks, 2,000 ratings, 60 days of clock-ins. Budget: p95 under %s. %d warm requests per page after one cold request, through the full app (real session and middleware) on CI's Postgres 18.\n\n",
		seedTook.Round(time.Millisecond), perfBudget, warm)
	b.WriteString("| Page | Status | Size | Cold | p50 | p95 | Max | |\n|---|---|---|---|---|---|---|---|\n")
	for _, r := range results {
		mark := "✅"
		if r.status != http.StatusOK || r.p95 > perfBudget {
			mark = "❌"
		}
		fmt.Fprintf(&b, "| `%s` | %d | %d KB | %s | %s | %s | %s | %s |\n", r.path, r.status, r.bytes/1024,
			ms(r.cold), ms(r.p50), ms(r.p95), ms(r.m), mark)
	}
	fmt.Fprintf(&b, "\n**Concurrent (8 users, 5 s):** %d requests, p50 %s, p95 %s, max %s, server errors %d.\n",
		len(concTimes), ms(percentile(concTimes, 50)), ms(percentile(concTimes, 95)), ms(percentile(concTimes, 100)), errorsSeen)
	fmt.Fprintf(&b, "\n**Tenant isolation:** another business's customer %s.\n", map[bool]string{false: "never appeared ✅", true: "APPEARED ❌"}[leak])
	report := b.String()
	t.Log("\n" + report)
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			f.WriteString(report)
			f.Close()
		}
	}
	if leak {
		t.Error("another workspace's data appeared")
	}
	if errorsSeen > 0 {
		t.Errorf("%d server errors under concurrent load", errorsSeen)
	}
	if failed {
		t.Error("some pages failed or are over budget; see the table")
	}
}

func percentile(d []time.Duration, p int) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := (len(s)*p+99)/100 - 1
	if i < 0 {
		i = 0
	}
	return s[i]
}

func ms(d time.Duration) string { return fmt.Sprintf("%d ms", d.Milliseconds()) }

func stripComments(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
