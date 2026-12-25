package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/posreport"

	"github.com/jackc/pgx/v5/pgconn"
)

func posDay(n int) time.Time { return time.Date(2026, 11, n, 0, 0, 0, 0, time.UTC) }

// dailySnap sells one mug a day at the given amount.
func dailySnap(net int64, days ...int) posreport.Snapshot {
	var rep posreport.Report
	rep.Kind = posreport.ItemSales
	for _, d := range days {
		cost := net / 2
		rep.Lines = append(rep.Lines, posreport.Line{Date: posDay(d), Name: "Mug", QtyMilli: 1000, NetCents: net, CostCents: &cost})
	}
	return posreport.Snap(rep)
}

func periodSnap(net int64, first, last int) posreport.Snapshot {
	s := posreport.Snap(posreport.Report{Kind: posreport.ItemSales, Lines: []posreport.Line{{Name: "Mug", NetCents: net}}})
	s.Cover(posDay(first), posDay(last))
	return s
}

type posImportFixture struct {
	posFixture
	t     *testing.T
	store *PosImports
}

func newPosImportFixture(t *testing.T, tag string) posImportFixture {
	f := newPOSFixture(t, tag)
	return posImportFixture{f, t, NewPosImports(f.repos)}
}

func (f posImportFixture) keep(ws int, register string, s posreport.Snapshot, answer PosAnswer, known ...int64) (int64, error) {
	return f.store.Keep(context.Background(), PosKeep{WorkspaceID: ws, Actor: domain.User{ID: f.actor.ID, Email: "owner@example.test"},
		Register: register, FileName: "week.csv", Report: s, Answer: answer, Known: known})
}

func (f posImportFixture) mustKeep(ws int, register string, s posreport.Snapshot, answer PosAnswer, known ...int64) int64 {
	f.t.Helper()
	id, err := f.keep(ws, register, s, answer, known...)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// sales is what counts for 1 to 30 November.
func (f posImportFixture) sales(ws int) (net int64, p PosPeriodSales) {
	f.t.Helper()
	p, err := f.store.Period(context.Background(), ws, posDay(1), posDay(30))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, x := range p.Facts {
		net += x.NetCents
	}
	return net, p
}

func (f posImportFixture) want(ws int, net int64, when string) {
	f.t.Helper()
	if got, _ := f.sales(ws); got != net {
		f.t.Errorf("%s: sales %d, want %d", when, got, net)
	}
}

// Days that are kept already are replaced or left alone, never added, and
// removing the newer report gives them back.
func TestPosImportOverlapAndUndo(t *testing.T) {
	f := newPosImportFixture(t, "pos-overlap")
	ctx, ws := context.Background(), f.ws.ID

	first := f.mustKeep(ws, "Main register", dailySnap(1000, 2, 3, 4), PosAsk)
	f.want(ws, 3000, "first report")

	var kept *PosKept
	if _, err := f.keep(ws, "Another name", dailySnap(1000, 4, 3, 2), PosBoth, first); !errors.As(err, &kept) || kept.Import.ID != first {
		t.Fatalf("the same sales again: %v", err)
	}

	// 4 and 5 November, in other capitals: the same register.
	second := dailySnap(1500, 4, 5)
	var ask *PosOverlapping
	for _, answer := range []PosAnswer{PosAsk, PosBoth} {
		if _, err := f.keep(ws, "MAIN register", second, answer, first); !errors.As(err, &ask) || len(ask.SameRegister) != 1 || len(ask.SameRegister[0].Days) != 1 || ask.SameRegister[0].NetCents != 1000 {
			t.Fatalf("answer %q to an overlap: %v", answer, err)
		}
	}
	if _, err := f.keep(ws, "Main register", second, PosReplace); !errors.As(err, &ask) {
		t.Fatalf("replacing a report the owner wasn't shown: %v", err)
	}
	f.want(ws, 3000, "after refusals")
	newer := f.mustKeep(ws, "MAIN register", second, PosReplace, first)
	f.want(ws, 1000+1000+1500+1500, "after replacing 4 November")
	i, _, days, err := f.store.Get(ctx, ws, first)
	if err != nil || i.Days != 3 || i.Counted != 2 || len(days) != 2 {
		t.Fatalf("the older report: %+v %v %v", i, days, err)
	}
	if i, _, _, _ := f.store.Get(ctx, ws, newer); i.Register != "Main register" {
		t.Errorf("register %q", i.Register)
	}

	// A total for the period can't be cut up, and takes over every day.
	week := periodSnap(9000, 1, 7)
	if _, err := f.keep(ws, "Main register", week, PosReplace, first); !errors.As(err, &ask) || len(ask.SameRegister) != 2 {
		t.Fatalf("an answer about one of two reports: %v", err)
	}
	total := f.mustKeep(ws, "Main register", week, PosReplace, first, newer)
	f.want(ws, 9000, "a week's total")
	var whole *PosWhole
	if _, err := f.keep(ws, "Main register", dailySnap(700, 6), PosReplace, total); !errors.As(err, &whole) || whole.Import.ID != total {
		t.Fatalf("one day out of a week's total: %v", err)
	}
	if p, err := f.store.Period(ctx, ws, posDay(2), posDay(30)); err != nil || len(p.Facts) != 0 || len(p.Partial) != 1 || len(p.Registers[0].Missing) != 23 {
		t.Fatalf("a week's total partly in the period: %+v %v", p, err)
	}

	// Undo, newest first.
	remove := func(ws int, id int64) error {
		return f.store.Remove(ctx, ws, domain.User{ID: f.actor.ID, Email: "owner@example.test"}, id)
	}
	if err := remove(f.other.ID, total); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another business removes a report: %v", err)
	}
	if err := remove(ws, total); err != nil {
		t.Fatal(err)
	}
	f.want(ws, 5000, "after removing the week")
	if err := remove(ws, newer); err != nil {
		t.Fatal(err)
	}
	f.want(ws, 3000, "after removing the second")
	if err := remove(ws, first); err != nil {
		t.Fatal(err)
	}
	if err := remove(ws, first); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removing twice: %v", err)
	}
	f.want(ws, 0, "after removing all")

	var audit string
	if err := f.pool.QueryRow(ctx, `SELECT string_agg(action || ' ' || fields[1] || ' by ' || actor_label, E'\n' ORDER BY id) FROM audit_events WHERE workspace_id = $1 AND subject = 'register report'`, ws).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if want := strings.Join([]string{
		"insert kept Main register, 2026-11-02 to 2026-11-04 by owner@example.test",
		"insert kept Main register, 2026-11-04 to 2026-11-05, replacing 1 day by owner@example.test",
		"insert kept Main register, 2026-11-01 to 2026-11-07, replacing 4 days by owner@example.test",
		"delete removed Main register, 2026-11-01 to 2026-11-07, giving 4 days back to earlier reports by owner@example.test",
		"delete removed Main register, 2026-11-04 to 2026-11-05, giving 1 day back to earlier reports by owner@example.test",
		"delete removed Main register, 2026-11-02 to 2026-11-04 by owner@example.test",
	}, "\n"); audit != want {
		t.Errorf("audit:\n%s\nwant:\n%s", audit, want)
	}
	// Everything went, and it can be kept again.
	f.mustKeep(ws, "Main register", dailySnap(1000, 2, 3, 4), PosAsk)
}

// A total for several days gets them back only when all of them are free.
func TestPosImportUndoWholePeriod(t *testing.T) {
	f := newPosImportFixture(t, "pos-undo-period")
	ctx, ws := context.Background(), f.ws.ID
	week := f.mustKeep(ws, "Main", periodSnap(7000, 1, 7), PosAsk)
	days := f.mustKeep(ws, "Main", dailySnap(900, 1, 2, 3, 4, 5, 6, 7), PosReplace, week)
	day3 := f.mustKeep(ws, "Main", dailySnap(500, 3), PosReplace, days)
	f.want(ws, 6*900+500, "by day")
	actor := domain.User{ID: f.actor.ID}
	if err := f.store.Remove(ctx, ws, actor, days); err != nil {
		t.Fatal(err)
	}
	f.want(ws, 500, "3 November is still taken, so the week can't come back")
	if err := f.store.Remove(ctx, ws, actor, day3); err != nil {
		t.Fatal(err)
	}
	f.want(ws, 7000, "all seven days are free")
}

func TestPosImportRegistersAndBusinesses(t *testing.T) {
	f := newPosImportFixture(t, "pos-registers")
	ctx, ws, other := context.Background(), f.ws.ID, f.other.ID
	front := f.mustKeep(ws, "Front", dailySnap(1000, 2), PosAsk)

	// A new name for the same day could be the same register.
	var ask *PosOverlapping
	for _, answer := range []PosAnswer{PosAsk, PosReplace} {
		if _, err := f.keep(ws, "Back", dailySnap(300, 2), answer, front); !errors.As(err, &ask) || len(ask.SameRegister) != 0 || len(ask.OtherRegisters) != 1 {
			t.Fatalf("answer %q about a new register: %v", answer, err)
		}
	}
	f.mustKeep(ws, "Back", dailySnap(300, 2), PosBoth, front)
	f.want(ws, 1300, "two registers")
	front3 := f.mustKeep(ws, "Front", dailySnap(1100, 3), PosAsk)
	f.mustKeep(ws, "Back", dailySnap(310, 3), PosAsk) // a register it knows
	if _, err := f.keep(ws, "Back", dailySnap(320, 3, 4), PosReplace, front3); !errors.As(err, &ask) {
		t.Fatalf("replacing in one register with another's report known: %v", err)
	}

	// The other business keeps the very same sales, for itself.
	theirs := f.mustKeep(other, "Front", dailySnap(1000, 2), PosAsk)
	f.want(other, 1000, "the other business")
	f.want(ws, 2710, "this business")
	if _, _, _, err := f.store.Get(ctx, ws, theirs); !errors.Is(err, ErrNotFound) {
		t.Errorf("reading another business's report: %v", err)
	}
	if list, _, err := f.store.List(ctx, other, 0, 50); err != nil || len(list) != 1 || list[0].ID != theirs {
		t.Errorf("the other business's list: %+v %v", list, err)
	}
	if names, err := f.store.Registers(ctx, other); err != nil || len(names) != 1 {
		t.Errorf("the other business's registers: %v %v", names, err)
	}
	if o, err := f.store.Overlaps(ctx, other, []time.Time{posDay(3)}); err != nil || len(o) != 0 {
		t.Errorf("the other business overlaps this one: %+v %v", o, err)
	}
	if same, err := f.store.Same(ctx, other, dailySnap(1100, 3).Fingerprint); err != nil || same != nil {
		t.Errorf("the other business has this one's report: %+v %v", same, err)
	}
	// Nor can a row point at another business's report.
	var pg *pgconn.PgError
	if _, err := f.pool.Exec(ctx, `INSERT INTO pos_import_days (workspace_id, register_key, day, import_id) VALUES ($1, 'x', '2026-11-20', $2)`, ws, theirs); !errors.As(err, &pg) || pg.Code != "23503" {
		t.Errorf("a day of another business's report: %v", err)
	}
}

// Two saves at the same moment: one counts. The lock decides, and the keys
// hold without it.
func TestPosImportRace(t *testing.T) {
	f := newPosImportFixture(t, "pos-race")
	ctx, ws := context.Background(), f.ws.ID
	race := func(snap func(n int) posreport.Snapshot) (saved int) {
		t.Helper()
		const people = 8
		errs := make([]error, people)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for n := range people {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[n] = f.keep(ws, "Main", snap(n), PosAsk)
			}()
		}
		close(start)
		wg.Wait()
		var kept *PosKept
		var ask *PosOverlapping
		for _, err := range errs {
			switch {
			case err == nil:
				saved++
			case !errors.As(err, &kept) && !errors.As(err, &ask):
				t.Errorf("a save failed: %v", err)
			}
		}
		return saved
	}
	for round := range 5 {
		if n := race(func(int) posreport.Snapshot { return dailySnap(1000, 1+round) }); n != 1 {
			t.Errorf("round %d: the same report was kept %d times", round, n)
		}
		if n := race(func(n int) posreport.Snapshot { return dailySnap(int64(2000+n), 11+round) }); n != 1 {
			t.Errorf("round %d: %d reports count for one day", round, n)
		}
	}
	// Two people remove the same report.
	list, _, err := f.store.List(ctx, ws, 0, 50)
	if err != nil || len(list) != 10 {
		t.Fatalf("%d reports kept: %v", len(list), err)
	}
	var wg sync.WaitGroup
	removed := make([]error, 4)
	for n := range removed {
		wg.Add(1)
		go func() { defer wg.Done(); removed[n] = f.store.Remove(ctx, ws, f.actor, list[0].ID) }()
	}
	wg.Wait()
	gone := 0
	for _, err := range removed {
		if errors.Is(err, ErrNotFound) {
			gone++
		} else if err != nil {
			t.Error(err)
		}
	}
	if gone != 3 {
		t.Errorf("%d of 4 removals found nothing, want 3", gone)
	}

	// Without the lock.
	var pg *pgconn.PgError
	_, err = f.pool.Exec(ctx, `INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, by_day, fingerprint, row_count, skipped_count, net_cents, tax_cents, includes_tax, created_email)
		SELECT workspace_id, 'Elsewhere', kind, file_name, first_day, last_day, by_day, fingerprint, 1, 0, 0, 0, false, '' FROM pos_imports WHERE id = $1`, list[1].ID)
	if !errors.As(err, &pg) || pg.ConstraintName != "pos_imports_fingerprint" {
		t.Errorf("the same sales twice: %v", err)
	}
	_, err = f.pool.Exec(ctx, `INSERT INTO pos_import_days SELECT workspace_id, register_key, day, $2 FROM pos_import_days WHERE import_id = $1`, list[1].ID, list[2].ID)
	if !errors.As(err, &pg) || pg.ConstraintName != "pos_import_days_once" {
		t.Errorf("one day in two reports: %v", err)
	}
}

// Sales with tax in them are never summed with sales without, and a summed
// period reads as its days do.
func TestPosImportPeriod(t *testing.T) {
	f := newPosImportFixture(t, "pos-period")
	ws := f.ws.ID
	f.mustKeep(ws, "Main", dailySnap(1000, 1, 2, 3), PosAsk)
	taxed := dailySnap(1080, 4)
	taxed.IncludesTax = true
	f.mustKeep(ws, "Main", taxed, PosAsk)
	f.mustKeep(ws, "Main", periodSnap(5000, 6, 8), PosAsk)
	net, p := f.sales(ws)
	if net != 8000 || len(p.Taxed) != 1 || p.Taxed[0].NetCents != 1080 || len(p.Registers) != 1 {
		t.Fatalf("sales %d, %+v", net, p)
	}
	r := p.Registers[0]
	if len(r.Sales) != 4 || !r.Sales[3].IncludesTax || len(r.Periods) != 1 || len(r.Missing) != 23 || !r.Missing[0].Equal(posDay(5)) {
		t.Errorf("days: %+v", r)
	}
	// Mugs with a cost and mugs without stay apart.
	if len(p.Facts) != 2 || (p.Facts[0].CostCents == nil) == (p.Facts[1].CostCents == nil) {
		t.Errorf("facts %+v", p.Facts)
	}
}

// Deleting a business takes its kept reports with it, and only its own.
func TestPosImportDeletedWithBusiness(t *testing.T) {
	f := newPosImportFixture(t, "pos-delete")
	ctx := context.Background()
	for _, ws := range []int{f.ws.ID, f.other.ID} {
		a := f.mustKeep(ws, "Main", dailySnap(1000, 1, 2), PosAsk)
		f.mustKeep(ws, "Main", periodSnap(1000, 1, 5), PosReplace, a)
	}
	var fixed bool
	if err := f.pool.QueryRow(ctx, `SELECT workspace_has_amounts($1)`, f.ws.ID).Scan(&fixed); err != nil || !fixed {
		t.Errorf("a kept report doesn't fix the currency: %v", err)
	}
	if err := DeleteWorkspace(ctx, f.repos, f.ws.ID, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]int{"pos_imports": 2, "pos_import_facts": 3, "pos_import_days": 5} {
		for ws, want := range map[int]int{f.ws.ID: 0, f.other.ID: want} {
			var n int
			if err := f.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE workspace_id = $1`, table), ws).Scan(&n); err != nil || n != want {
				t.Errorf("%s of business %d: %d rows, want %d (%v)", table, ws, n, want, err)
			}
		}
	}
}
