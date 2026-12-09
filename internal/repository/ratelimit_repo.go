package repository

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

// RateLimitStore counts rate-limited events in Postgres so every app
// machine shares the same counts. Windows are fixed (aligned to the epoch)
// and use the database clock, so machines agree on where a window starts.
type RateLimitStore struct{ repos *Repositories }

func NewRateLimitStore(r *Repositories) *RateLimitStore { return &RateLimitStore{repos: r} }

// Hit records one event for key in the current window and returns how many
// events key now has in that window, including this one.
func (s *RateLimitStore) Hit(ctx context.Context, key string, window time.Duration) (int, error) {
	secs := int64(window / time.Second)
	if secs < 1 {
		secs = 1
	}
	var hits int
	err := s.repos.DB.QueryRow(ctx, `
		INSERT INTO rate_limit_hits (key, window_start)
		VALUES ($1, to_timestamp(floor(extract(epoch FROM now()) / $2) * $2))
		ON CONFLICT (key, window_start) DO UPDATE SET hits = rate_limit_hits.hits + 1
		RETURNING hits`, key, secs).Scan(&hits)
	if err != nil {
		return 0, fmt.Errorf("rate limit hit: %w", err)
	}
	// Now and then, on a key's first event in a window, sweep windows that
	// ended long ago. No limiter uses a window longer than a day.
	if hits == 1 && rand.IntN(100) == 0 {
		// A failed sweep only delays cleanup; the count is still right.
		_, _ = s.repos.DB.Exec(ctx,
			`DELETE FROM rate_limit_hits WHERE window_start < now() - interval '2 days'`)
	}
	return hits, nil
}
