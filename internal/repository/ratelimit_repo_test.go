package repository

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRateLimitStoreCountsAcrossCallers(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	key := "test:" + time.Now().Format(time.RFC3339Nano)
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM rate_limit_hits WHERE key LIKE $1`, key+"%") })

	// Two stores stand in for two app machines; hits race in parallel.
	a, b := NewRateLimitStore(New(pool)), NewRateLimitStore(New(pool))
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		s := a
		if i%2 == 1 {
			s = b
		}
		go func() {
			defer wg.Done()
			if _, err := s.Hit(ctx, key, time.Hour); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	if _, err := a.Hit(ctx, key, time.Hour); err != nil {
		t.Fatal(err)
	}
	// Sum over windows in case the hour rolled over mid-test.
	var total int
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(hits), 0) FROM rate_limit_hits WHERE key = $1`, key).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 11 {
		t.Fatalf("hits = %d, want 11 (no lost updates between machines)", total)
	}

	other, err := a.Hit(ctx, key+":other", time.Hour)
	if err != nil || other != 1 {
		t.Fatalf("other key: %d, %v", other, err)
	}

	// Windows that ended days ago are swept eventually; force one now.
	if _, err := pool.Exec(ctx, `INSERT INTO rate_limit_hits (key, window_start, hits) VALUES ($1, now() - interval '3 days', 5)`, key+":old"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ { // ~1% of first hits sweep
		if _, err := a.Hit(ctx, key+":sweep:"+time.Now().Format(time.RFC3339Nano), time.Hour); err != nil {
			t.Fatal(err)
		}
		var left bool
		pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rate_limit_hits WHERE key = $1)`, key+":old").Scan(&left)
		if !left {
			return
		}
	}
	t.Fatal("expired window was never swept")
}
