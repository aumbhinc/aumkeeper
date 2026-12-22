package repository

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A staff edit queued behind revocation must see the committed revocation,
// even if its first statement took a snapshot while the grant was active.
func TestSupportRevocationWhileEditQueued(t *testing.T) {
	f := newDelegationFixture(t)
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	if err := GrantDelegation(ctx, f.pool, f.ownerA, "delegate-a@example.test", f.a, []string{"info"}, 7, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Hold the same lock as RevokeDelegation, leaving the change uncommitted
	// until PostgreSQL confirms that the edit is waiting on this transaction.
	owner, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(context.Background())
	if _, err := owner.Exec(ctx, "SELECT 1 FROM workspaces WHERE id=$1 FOR UPDATE", f.a); err != nil {
		t.Fatal(err)
	}
	tag, err := owner.Exec(ctx, `UPDATE support_delegations SET revoked_at=now(), revoked_by_user_id=$2
		WHERE workspace_id=$1 AND revoked_at IS NULL`, f.a, f.ownerA)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("revoke: %v, %v", tag, err)
	}

	edit, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := int32(edit.Conn().PgConn().PID())
	type result struct {
		delegated bool
		err       error
	}
	done := make(chan result, 1)
	go func() {
		defer edit.Rollback(context.Background())
		delegated, err := lockEditable(ctx, edit, f.a, "info")
		done <- result{delegated, err}
	}()

	for {
		select {
		case got := <-done:
			t.Fatalf("edit returned before revocation committed: %+v", got)
		default:
		}
		var waiting bool
		if err := owner.QueryRow(ctx, "SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))", pid).Scan(&waiting); err != nil {
			t.Fatalf("waiting for edit to block: %v", err)
		}
		if waiting {
			break
		}
	}
	if err := owner.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if ctx.Err() != nil || got.delegated || !errors.Is(got.err, ErrNotProspect) {
			t.Fatalf("queued edit after revoke: delegated=%t err=%v context=%v", got.delegated, got.err, ctx.Err())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
