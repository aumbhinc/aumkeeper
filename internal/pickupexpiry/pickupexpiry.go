// Package pickupexpiry cancels online pickup orders past the deadlines in
// their store's rules (#527, #1556): 48 hours to accept by default, and none
// to collect. Only orders placed after the recorded go-live moment are ever
// touched, each run is capped, and every run logs what it did.
package pickupexpiry

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// lockID is the advisory lock that keeps one expiry run active across all
// app machines (an arbitrary constant, distinct from the migration lock).
const lockID = 727002

// Enabled reports whether the scheduler should start: on unless
// PICKUP_EXPIRY_DISABLED is "true".
func Enabled(getenv func(string) string) bool {
	return getenv("PICKUP_EXPIRY_DISABLED") != "true"
}

// Worker runs the expiry on a timer.
type Worker struct {
	DB        *pgxpool.Pool
	MaxPerRun int // per tick; default repository.DefaultExpireMaxPerRun
	Now       func() time.Time
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// RunOnce does one capped run. It does nothing when another machine holds
// the lock or when no go-live moment is recorded. The first error is
// returned after the whole run; the counts are logged either way.
func (w *Worker) RunOnce(ctx context.Context) (repository.ExpireResult, error) {
	var res repository.ExpireResult
	conn, err := w.DB.Acquire(ctx)
	if err != nil {
		return res, fmt.Errorf("pickup expiry: %w", err)
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, lockID).Scan(&got); err != nil {
		return res, fmt.Errorf("pickup expiry lock: %w", err)
	}
	if !got {
		return res, nil // another machine is running it
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)

	repo := repository.NewPickupWorkflowRepository(repository.New(w.DB))
	goLive, ok, err := repo.PickupExpiryGoLive(ctx)
	if err != nil {
		return res, err
	}
	if !ok {
		log.Printf("⚠️ pickup expiry skipped: no go-live time recorded")
		return res, nil
	}
	res, err = repo.ExpireUnacceptedWith(ctx, repository.ExpireOptions{
		Now: w.now(), MaxPerRun: w.MaxPerRun, GoLive: goLive,
	})
	if res.Expired+res.Skipped+res.Failed > 0 || res.Capped || err != nil {
		log.Printf("pickup expiry: expired=%d skipped=%d failed=%d capped=%t go_live=%s",
			res.Expired, res.Skipped, res.Failed, res.Capped, goLive.UTC().Format(time.RFC3339))
	}
	return res, err
}

// Run calls RunOnce after first, then every interval, until ctx ends.
func (w *Worker) Run(ctx context.Context, first, interval time.Duration) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if _, err := w.RunOnce(runCtx); err != nil {
			log.Printf("❌ pickup expiry: %v", err)
		}
		cancel()
		timer.Reset(interval)
	}
}

// FromEnv builds the worker, or returns nil when the switch is off.
func FromEnv(db *pgxpool.Pool) *Worker {
	if !Enabled(os.Getenv) {
		log.Println("pickup expiry is switched off (PICKUP_EXPIRY_DISABLED=true)")
		return nil
	}
	return &Worker{DB: db}
}
