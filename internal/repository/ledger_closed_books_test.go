package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// Closing the books also freezes the entries typed on the Ledger page: none
// can be added to or deleted from a closed month (#1486).
func TestClosedBooksRefuseLedgerEntries(t *testing.T) {
	f := newPOSFixture(t, "ledger-closed-books")
	ctx := context.Background()
	ledger, locks := NewLedgerRepository(f.repos), NewBooksLock(f.repos)
	last := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	entry := func(ws int, day time.Time, key string) domain.LedgerEntry {
		return domain.LedgerEntry{WorkspaceID: ws, Date: day, Kind: domain.LedgerExpense, Category: "Rent", Amount: 500, RequestKey: key}
	}
	add := func(e domain.LedgerEntry) (domain.LedgerEntry, error) { return ledger.Create(ctx, e, f.ws.CreatedBy) }
	november, err := add(entry(f.ws.ID, last, "november-rent-key-1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := locks.Close(ctx, f.ws.ID, f.ws.CreatedBy, last); err != nil {
		t.Fatal(err)
	}
	rows := func(ws int) int {
		return f.count(t, `SELECT COUNT(*) FROM ledger_entries WHERE workspace_id = $1`, ws)
	}

	for _, key := range []string{"", "late-november-key-1"} {
		if _, err := add(entry(f.ws.ID, last, key)); !errors.Is(err, accounting.ErrPeriodClosed) {
			t.Errorf("add on the closed day (key %q): %v", key, err)
		}
	}
	if err := ledger.Delete(ctx, f.ws.ID, november.ID, 0); !errors.Is(err, accounting.ErrPeriodClosed) {
		t.Errorf("delete a closed entry: %v", err)
	}
	if n := rows(f.ws.ID); n != 1 {
		t.Fatalf("%d entries in the closed month, want the original 1", n)
	}
	// A repeat of the saved form still answers with its entry.
	if again, err := add(entry(f.ws.ID, last, "november-rent-key-1")); err != nil || again.ID != november.ID {
		t.Errorf("repeat of a saved entry: %+v, %v", again, err)
	}
	// Another business can't learn about the entry, and isn't closed.
	if err := ledger.Delete(ctx, f.other.ID, november.ID, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business's delete: %v", err)
	}
	if _, err := ledger.Create(ctx, entry(f.other.ID, last, ""), f.other.CreatedBy); err != nil {
		t.Errorf("another business's entry: %v", err)
	}

	// The next day is open.
	december, err := add(entry(f.ws.ID, last.AddDate(0, 0, 1), "late-november-key-1"))
	if err != nil {
		t.Fatalf("the refused key must stay usable: %v", err)
	}
	if err := ledger.Delete(ctx, f.ws.ID, december.ID, 0); err != nil {
		t.Errorf("delete an open entry: %v", err)
	}
	if err := locks.Reopen(ctx, f.ws.ID, f.ws.CreatedBy, time.Time{}, "Wrong rent"); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Delete(ctx, f.ws.ID, november.ID, 0); err != nil || rows(f.ws.ID) != 0 {
		t.Errorf("delete after reopening: %v, %d left", err, rows(f.ws.ID))
	}
}
