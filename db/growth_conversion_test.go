package db

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestGrowthConversionLedger(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx, "INSERT INTO workspaces (name) VALUES ('growth regression') RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := tx.Exec(ctx, "INSERT INTO growth_conversion_events (workspace_id, event_type) VALUES ($1, 'workspace_created') ON CONFLICT DO NOTHING", id); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM growth_conversion_events WHERE workspace_id = $1", id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected one event, got %d: %v", count, err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM workspaces WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM growth_conversion_events WHERE workspace_id = $1", id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected cascade deletion, got %d: %v", count, err)
	}
}
