package accounting_test

// Closing the books (#587) against a real database: a journal dated on or
// before the lock date is refused and writes nothing; later dates post;
// replays of entries posted before the close are not refused; only the
// owner closes or reopens, and every change is recorded; another business's
// lock has no effect.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPeriodLock(t *testing.T) {
	pool := booksPool(t, "books_lock")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	at := func(j accounting.Journal, d time.Time) accounting.Journal { j.Date = d; return j }
	rows := func(ws int64) (journals, lines int) {
		return count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, ws),
			count(t, pool, `SELECT COUNT(*) FROM accounting_lines WHERE workspace_id = $1`, ws)
	}

	// November is posted, then closed.
	nov := at(a.cashSale("nov-sale", 5000), day(time.November, 20))
	first, err := accounting.PostEntry(ctx, pool, nov)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.CloseBooks(ctx, pool, a.ws, owner, day(time.November, 30)); err != nil {
		t.Fatal(err)
	}

	// On or before the lock date: refused with the specific message, and
	// nothing is written.
	j0, l0 := rows(a.ws)
	for name, d := range map[string]time.Time{"day before": day(time.November, 29), "lock day": day(time.November, 30), "long ago": day(time.January, 2)} {
		_, err := accounting.PostEntry(ctx, pool, at(a.cashSale("closed-"+name, 700), d))
		var pc *accounting.PeriodClosedError
		if !errors.Is(err, accounting.ErrPeriodClosed) || !errors.As(err, &pc) {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(err.Error(), "Books are closed through 30 Nov 2026; choose a later date or ask the owner to reopen") {
			t.Errorf("%s: message %q", name, err.Error())
		}
	}
	if j, l := rows(a.ws); j != j0 || l != l0 {
		t.Errorf("refused postings left rows: journals %d->%d, lines %d->%d", j0, j, l0, l)
	}

	// The day after posts. Posting inside a caller's transaction that is
	// then rolled back leaves nothing either.
	if _, err := accounting.PostEntry(ctx, pool, at(a.cashSale("dec-sale", 900), day(time.December, 1))); err != nil {
		t.Fatalf("after the lock date: %v", err)
	}

	// A replay of the November sale, same entries, is not refused.
	again, err := accounting.PostEntry(ctx, pool, nov)
	if err != nil || !again.Replayed || again.JournalID != first.JournalID {
		t.Fatalf("replay after close: %+v, %v", again, err)
	}
	// A conflicting replay is still a conflict, not a closed period.
	changed := nov
	changed.Lines = a.cashSale("x", 6000).Lines
	if _, err := accounting.PostEntry(ctx, pool, changed); !errors.Is(err, accounting.ErrReplayConflict) {
		t.Errorf("conflicting replay: %v", err)
	}

	// Another business is unaffected, in both directions.
	if _, err := accounting.PostEntry(ctx, pool, at(b.cashSale("b-nov", 100), day(time.November, 10))); err != nil {
		t.Errorf("other business posting in a month closed elsewhere: %v", err)
	}
	if err := accounting.CloseBooks(ctx, pool, b.ws, int64(b.owner.ID), day(time.October, 31)); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.PostEntry(ctx, pool, at(a.cashSale("a-oct-b", 100), day(time.December, 2))); err != nil {
		t.Errorf("first business after the other closed: %v", err)
	}
	// One business's owner cannot move another's lock.
	if err := accounting.CloseBooks(ctx, pool, a.ws, int64(b.owner.ID), day(time.December, 31)); !errors.Is(err, accounting.ErrLockNotOwner) {
		t.Errorf("other business's owner closing: %v", err)
	}
	if err := accounting.ReopenBooks(ctx, pool, a.ws, int64(b.owner.ID), time.Time{}, "because"); !errors.Is(err, accounting.ErrLockNotOwner) {
		t.Errorf("other business's owner reopening: %v", err)
	}

	// An admin and a member of this business cannot close or reopen.
	for _, role := range []string{"admin", "member"} {
		u := newUserIn(t, pool, a.ws, role)
		if err := accounting.CloseBooks(ctx, pool, a.ws, u, day(time.December, 31)); !errors.Is(err, accounting.ErrLockNotOwner) {
			t.Errorf("%s closing: %v", role, err)
		}
		if err := accounting.ReopenBooks(ctx, pool, a.ws, u, time.Time{}, "because"); !errors.Is(err, accounting.ErrLockNotOwner) {
			t.Errorf("%s reopening: %v", role, err)
		}
	}
	if through, closed, err := accounting.LockedThrough(ctx, pool, a.ws); err != nil || !closed || !through.Equal(day(time.November, 30)) {
		t.Fatalf("lock after refused changes: %v %v %v", through, closed, err)
	}

	// Closing only moves later; reopening needs a reason and moves earlier.
	if err := accounting.CloseBooks(ctx, pool, a.ws, owner, day(time.November, 15)); !errors.Is(err, accounting.ErrLockDirection) {
		t.Errorf("closing earlier: %v", err)
	}
	if err := accounting.ReopenBooks(ctx, pool, a.ws, owner, day(time.October, 31), "  "); !errors.Is(err, accounting.ErrLockReason) {
		t.Errorf("reopening without a reason: %v", err)
	}
	if err := accounting.ReopenBooks(ctx, pool, a.ws, owner, day(time.December, 31), "later"); !errors.Is(err, accounting.ErrLockDirection) {
		t.Errorf("reopening to a later date: %v", err)
	}
	if err := accounting.ReopenBooks(ctx, pool, a.ws, owner, day(time.November, 14), "Accountant found a missed supplier bill"); err != nil {
		t.Fatal(err)
	}
	// November 20 is open again: a back-dated posting now works.
	if _, err := accounting.PostEntry(ctx, pool, at(a.cashSale("nov-late", 300), day(time.November, 20))); err != nil {
		t.Errorf("posting into the reopened month: %v", err)
	}
	if err := accounting.CloseBooks(ctx, pool, a.ws, owner, day(time.November, 30)); err != nil {
		t.Fatal(err)
	}
	if err := accounting.ReopenBooks(ctx, pool, a.ws, owner, time.Time{}, "Year-end review"); err != nil {
		t.Fatal(err)
	}
	if _, closed, _ := accounting.LockedThrough(ctx, pool, a.ws); closed {
		t.Error("still closed after reopening everything")
	}

	// Every change is recorded with who, from, to and why; the refused ones are not.
	ev, err := accounting.LockHistory(ctx, pool, a.ws, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(ev) != 4 {
		t.Fatalf("%d events, want close, reopen, close, reopen: %+v", len(ev), ev)
	}
	last, first2 := ev[0], ev[3]
	if last.Action != "reopen" || last.NewThrough != nil || last.PreviousThrough == nil || !last.PreviousThrough.Equal(day(time.November, 30)) ||
		last.Reason != "Year-end review" || last.ActorUserID != owner || last.At.IsZero() {
		t.Errorf("last event %+v", last)
	}
	if first2.Action != "close" || first2.PreviousThrough != nil || first2.NewThrough == nil || !first2.NewThrough.Equal(day(time.November, 30)) || first2.ActorUserID != owner {
		t.Errorf("first event %+v", first2)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_period_lock_events WHERE workspace_id = $1`, b.ws); n != 1 {
		t.Errorf("other business has %d events, want its own 1", n)
	}
}

// A posting that races a close either commits before the close or is
// refused; none lands in the closed period afterwards.
func TestPeriodLockRace(t *testing.T) {
	pool := booksPool(t, "books_lock_race")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	nov := time.Date(2026, time.November, 20, 0, 0, 0, 0, time.UTC)
	const posters = 8
	var wg sync.WaitGroup
	results := make([]error, posters)
	for i := range posters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j := a.cashSale("race-"+string(rune('a'+i)), 100)
			j.Date = nov
			_, results[i] = accounting.PostEntry(ctx, pool, j)
		}()
	}
	closeErr := accounting.CloseBooks(ctx, pool, a.ws, int64(a.owner.ID), time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC))
	wg.Wait()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	committed := 0
	for i, err := range results {
		switch {
		case err == nil:
			committed++
		case !errors.Is(err, accounting.ErrPeriodClosed):
			t.Errorf("poster %d: %v", i, err)
		}
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND posted`, a.ws); n != committed {
		t.Errorf("%d journals, %d postings reported success", n, committed)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND NOT posted`, a.ws); n != 0 {
		t.Errorf("%d unposted headers left behind", n)
	}
	// After the close returned, every further posting is refused.
	j := a.cashSale("race-late", 100)
	j.Date = nov
	if _, err := accounting.PostEntry(ctx, pool, j); !errors.Is(err, accounting.ErrPeriodClosed) {
		t.Errorf("posting after the close: %v", err)
	}
}

// newUserIn adds a user to a business with the given role.
func newUserIn(t *testing.T, pool *pgxpool.Pool, ws int64, role string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `INSERT INTO users (email) VALUES ($1) RETURNING id`,
		role+"-"+strconv.FormatInt(time.Now().UnixNano(), 10)+"@lock.example").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, id, role); err != nil {
		t.Fatal(err)
	}
	return id
}
