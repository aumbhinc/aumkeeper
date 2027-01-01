package repository

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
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
		Register: register, FileName: "week.csv", Report: s, Answer: answer, Known: known, Currency: "USD"})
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

// Two weeks, or two days, can sell exactly the same, and a file without days
// can't say so. The owner is asked, and the same report is still kept once.
func TestPosImportSameTotals(t *testing.T) {
	f := newPosImportFixture(t, "pos-same-totals")
	ctx, ws := context.Background(), f.ws.ID
	keep := func(register string, s posreport.Snapshot, other int64, answer PosAnswer, known ...int64) (int64, error) {
		return f.store.Keep(ctx, PosKeep{WorkspaceID: ws, Actor: domain.User{ID: f.actor.ID, Email: "owner@example.test"},
			Register: register, FileName: "week.csv", Report: s, Answer: answer, Known: known, Currency: "USD", OtherPeriod: other})
	}
	must := func(id int64, err error) int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	var kept *PosKept
	var totals *PosSameTotals
	first := must(keep("Kiosk", periodSnap(4500, 8, 14), 0, PosAsk))

	// Another week: only when the owner says so, about every one there is.
	if _, err := keep("Kiosk", periodSnap(4500, 1, 7), 0, PosAsk); !errors.As(err, &totals) || len(totals.Imports) != 1 || totals.Imports[0].ID != first {
		t.Fatalf("the same totals for other days: %v", err)
	}
	f.want(ws, 4500, "after the question")
	second := must(keep("Kiosk", periodSnap(4500, 1, 7), first, PosAsk))
	f.want(ws, 9000, "two weeks with the same totals")
	if _, err := keep("Kiosk", periodSnap(4500, 15, 21), first, PosAsk); !errors.As(err, &totals) || len(totals.Imports) != 2 || totals.Imports[0].ID != second {
		t.Fatalf("an answer about an older report only: %v", err)
	}
	if _, err := keep("Van", periodSnap(4500, 15, 21), 0, PosAsk); !errors.As(err, &totals) {
		t.Fatalf("the same totals for other days in another register: %v", err)
	}

	// The same week again, or some of its days, is the same report whatever
	// the owner answers, also under another name.
	for name, s := range map[string]posreport.Snapshot{"the same days": periodSnap(4500, 8, 14), "a day in common": periodSnap(4500, 14, 20), "inside it": periodSnap(4500, 9, 9)} {
		for _, register := range []string{"Kiosk", "KIOSK", "Van"} {
			for _, answer := range []PosAnswer{PosAsk, PosReplace, PosBoth} {
				if _, err := keep(register, s, second, answer, first, second); !errors.As(err, &kept) {
					t.Errorf("%s in %s, answer %q: %v", name, register, answer, err)
				}
			}
		}
	}
	f.want(ws, 9000, "after the repeats")

	// Read better, it takes the place of the first reading.
	better := posreport.Snap(posreport.Report{Kind: posreport.ItemSales, TaxUnclear: true, Lines: []posreport.Line{{Name: "Mug", NetCents: 4500}}})
	better.Cover(posDay(8), posDay(14))
	must(keep("Kiosk", better, second, PosReplace, first))
	f.want(ws, 9000, "after another reading of the first week")

	// Days work like weeks, and another business isn't told.
	day := must(keep("Kiosk", periodSnap(700, 22, 22), 0, PosAsk))
	must(keep("Kiosk", periodSnap(700, 23, 23), day, PosAsk))
	f.want(ws, 10400, "two days with the same totals")
	if found, err := f.store.SameTotals(ctx, f.other.ID, periodSnap(700, 22, 22).Sales); err != nil || len(found) != 0 {
		t.Errorf("the other business: %+v %v", found, err)
	}

	// At the same moment, one save of a new week goes through.
	var wg sync.WaitGroup
	errs := make([]error, 6)
	last := must(keep("Kiosk", periodSnap(700, 24, 24), day+1, PosAsk))
	for n := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[n] = keep("Kiosk", periodSnap(700, 25+n%2, 25+n%2), last, PosAsk) }()
	}
	wg.Wait()
	saved := 0
	for _, err := range errs {
		if err == nil {
			saved++
		} else if !errors.As(err, &kept) && !errors.As(err, &totals) {
			t.Errorf("a save failed: %v", err)
		}
	}
	if saved != 1 {
		t.Errorf("%d saves went through on one answer, want 1", saved)
	}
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

// A total comes back over an older report that stood in for it meanwhile.
func TestPosImportUndoOrder(t *testing.T) {
	f := newPosImportFixture(t, "pos-undo-order")
	ctx, ws := context.Background(), f.ws.ID
	remove := func(id int64) {
		t.Helper()
		if err := f.store.Remove(ctx, ws, domain.User{ID: f.actor.ID}, id); err != nil {
			t.Fatal(err)
		}
	}
	oldest := f.mustKeep(ws, "Main", dailySnap(100, 1, 2, 3, 4, 5, 6, 7), PosAsk)
	week := f.mustKeep(ws, "Main", periodSnap(7000, 1, 7), PosReplace, oldest)
	f.want(ws, 7000, "the week's total")
	days := f.mustKeep(ws, "Main", dailySnap(900, 1, 2, 3, 4, 5, 6, 7), PosReplace, week)
	day3 := f.mustKeep(ws, "Main", dailySnap(500, 3), PosReplace, days)
	remove(days)
	f.want(ws, 6*100+500, "the week can't come back, the oldest can")
	remove(day3)
	f.want(ws, 7000, "as after the week's total was kept")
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
	_, err = f.pool.Exec(ctx, `INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, through_day, by_day, sales_hash, fingerprint, row_count, skipped_count, net_cents, tax_cents, includes_tax, unsure, before_discounts, tax_unclear, created_email)
		SELECT workspace_id, 'Elsewhere', kind, file_name, first_day, last_day, through_day, by_day, sales_hash, fingerprint, 1, 0, 0, 0, false, false, false, false, '' FROM pos_imports WHERE id = $1`, list[1].ID)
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
	// Beside product files, which have tables of their own.
	if _, err := f.pool.Exec(ctx, `WITH i AS (INSERT INTO product_imports (workspace_id, status) SELECT unnest($1::bigint[]), 'done' RETURNING id, workspace_id)
		INSERT INTO product_import_rows (workspace_id, import_id, position, line, outcome) SELECT workspace_id, id, 1, 2, 'created' FROM i`, []int{f.ws.ID, f.other.ID}); err != nil {
		t.Fatal(err)
	}
	var fixed bool
	if err := f.pool.QueryRow(ctx, `SELECT workspace_has_amounts($1)`, f.ws.ID).Scan(&fixed); err != nil || !fixed {
		t.Errorf("a kept report doesn't fix the currency: %v", err)
	}
	// A report is being kept at that moment: it goes too, or isn't kept.
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); f.keep(f.ws.ID, "Main", dailySnap(int64(3000+n), 20+n), PosAsk) }()
	}
	if err := DeleteWorkspace(ctx, f.repos, f.ws.ID, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	for table, want := range map[string]int{"pos_imports": 2, "pos_import_facts": 3, "pos_import_days": 5, "product_imports": 1, "product_import_rows": 1} {
		for ws, want := range map[int]int{f.ws.ID: 0, f.other.ID: want} {
			var n int
			if err := f.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE workspace_id = $1`, table), ws).Scan(&n); err != nil || n != want {
				t.Errorf("%s of business %d: %d rows, want %d (%v)", table, ws, n, want, err)
			}
		}
	}
}

// Whatever was kept, replaced and removed before: removing a report leaves
// every day as it was before that report, no day counts twice, and a total
// for several days counts whole or not at all.
func TestPosImportUndoIsExact(t *testing.T) {
	f := newPosImportFixture(t, "pos-undo-exact")
	ctx, ws := context.Background(), f.ws.ID
	actor := domain.User{ID: f.actor.ID}
	state := func() string {
		t.Helper()
		var s string
		if err := f.pool.QueryRow(ctx, `SELECT COALESCE(string_agg(register_key || ' ' || day || ' ' || import_id, E'\n' ORDER BY register_key, day), '') FROM pos_import_days WHERE workspace_id = $1`, ws).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func() {
		t.Helper()
		var parts int
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM pos_imports i WHERE workspace_id = $1 AND NOT by_day
			AND (SELECT count(*) FROM pos_import_days d WHERE d.import_id = i.id) NOT IN (0, last_day - first_day + 1)`, ws).Scan(&parts); err != nil || parts != 0 {
			t.Fatalf("%d totals count for some of their days only: %v", parts, err)
		}
		// The rule itself, worked out from every report that is left.
		list, _, err := f.store.List(ctx, ws, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		holds := map[string]int64{}
		for _, i := range list { // the newest first
			days := i.Report(nil)
			var free []string
			for d := days.From; !d.After(days.To); d = d.AddDate(0, 0, 1) {
				if holds[d.Format(time.DateOnly)] == 0 {
					free = append(free, d.Format(time.DateOnly))
				}
			}
			if i.ByDay || len(free) == i.Days {
				for _, d := range free {
					holds[d] = i.ID
				}
			}
		}
		var want []string
		for d, id := range holds {
			want = append(want, fmt.Sprintf("main %s %d", d, id))
		}
		slices.Sort(want)
		if got := state(); got != strings.Join(want, "\n") {
			t.Fatalf("the days are\n%s\nwant\n%s", got, strings.Join(want, "\n"))
		}
	}
	r := rand.New(rand.NewPCG(1677, 5))
	var kept []int64
	whole := 0
	for step := range 250 {
		first := 1 + r.IntN(14)
		last := min(16, first+r.IntN(6))
		snap := periodSnap(int64(10_000+step), first, last)
		if r.IntN(3) > 0 {
			var days []int
			for d := first; d <= last; d++ {
				if r.IntN(4) > 0 || len(days) == 0 {
					days = append(days, d)
				}
			}
			snap = dailySnap(int64(10_000+step), days...)
		}
		before := state()
		id, err := f.keep(ws, "Main", snap, PosReplace, kept...)
		if errors.As(err, new(*PosWhole)) {
			if whole++; state() != before {
				t.Fatal("a refused report changed the days")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		check()
		if err := f.store.Remove(ctx, ws, actor, id); err != nil {
			t.Fatal(err)
		}
		if after := state(); after != before {
			t.Fatalf("step %d: before\n%s\nafter keeping and removing one\n%s", step, before, after)
		}
		if id, err = f.keep(ws, "Main", snap, PosReplace, kept...); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, id)
		if len(kept) > 8 { // any of them, not only the newest
			n := r.IntN(len(kept))
			if err := f.store.Remove(ctx, ws, actor, kept[n]); err != nil {
				t.Fatal(err)
			}
			kept = slices.Delete(kept, n, n+1)
			check()
		}
	}
	if whole == 0 || whole > 200 {
		t.Errorf("%d of 250 reports would have cut a total up; the test needs some of each", whole)
	}
}

// What the owner was told about a report stays with it, for this business.
func TestPosImportCautions(t *testing.T) {
	f := newPosImportFixture(t, "pos-cautions")
	ctx, ws := context.Background(), f.ws.ID
	stated := int64(900)
	rep := posreport.Report{Kind: posreport.ItemSales, From: posDay(1), To: posDay(7), Lines: []posreport.Line{{Date: posDay(3), Name: "Mug", NetCents: 1000}},
		StatedNetCents: &stated, Unsure: true, TaxUnclear: true, Cautions: []string{"Rows are missing.", "Tax\x00 may be in it."}}
	id := f.mustKeep(ws, "Main", posreport.Snap(rep), PosAsk)
	i, facts, days, err := f.store.Get(ctx, ws, id)
	if err != nil {
		t.Fatal(err)
	}
	// The report speaks for the whole week in its heading.
	if !i.First.Equal(posDay(1)) || !i.Last.Equal(posDay(7)) || len(days) != 7 || i.Days != 7 {
		t.Errorf("days %v of %+v", days, i)
	}
	if got := i.Report(facts); !got.Unsure || !got.TaxUnclear || got.BeforeDiscounts || len(got.Cautions) != 2 || got.Cautions[1] != "Tax may be in it." || *got.StatedNetCents != 900 {
		t.Errorf("the kept report: %+v", got)
	}
	_, p := f.sales(ws)
	if c := p.Counted(); len(c) != 1 || len(c[0].Cautions) != 2 || !c[0].Unsure {
		t.Errorf("the summary's reports: %+v", c)
	}
	if _, p := f.sales(f.other.ID); len(p.Counted()) != 0 || len(p.Registers) != 0 {
		t.Error("another business sees the report")
	}

	// Read again without a doubt: it takes the first one's place, and under
	// another register's name it is still the same sales.
	sure := rep
	sure.Unsure, sure.TaxUnclear, sure.Cautions = false, false, nil
	var kept *PosKept
	f.mustKeep(ws, "Second", dailySnap(5, 20), PosAsk)
	if _, err := f.keep(ws, "Second", posreport.Snap(sure), PosAsk); !errors.As(err, &kept) || kept.Import.ID != id {
		t.Errorf("the same sales, read in another way, in another register: %v", err)
	}
	var ask *PosOverlapping
	if _, err := f.keep(ws, "main", posreport.Snap(sure), PosAsk); !errors.As(err, &ask) {
		t.Errorf("read in another way: %v", err)
	}
	f.mustKeep(ws, "main", posreport.Snap(sure), PosReplace, id)
	f.want(ws, 1005, "after reading it again")
	if _, p := f.sales(ws); len(p.Counted()) != 2 || p.Counted()[0].Unsure {
		t.Errorf("the replaced report's warnings are still in the summary: %+v", p.Counted())
	}
}

// The currency can't change under a kept report, nor between reading a
// report and keeping it, even at the same moment.
func TestPosImportCurrency(t *testing.T) {
	f := newPosImportFixture(t, "pos-currency")
	ctx, ws := context.Background(), f.ws.ID
	data := NewWorkspaceDataStore(f.repos)
	id := f.mustKeep(ws, "Main", dailySnap(1000, 1), PosAsk)
	if err := data.SetCountry(ctx, ws, f.actor.ID, "NP"); !errors.Is(err, ErrCurrencyFixed) {
		t.Fatalf("changing the currency under a kept report: %v", err)
	}
	if err := f.store.Remove(ctx, ws, f.actor, id); err != nil {
		t.Fatal(err)
	}
	if err := data.SetCountry(ctx, ws, f.actor.ID, "NP"); err != nil {
		t.Fatalf("nothing is kept any more: %v", err)
	}
	if _, err := f.keep(ws, "Main", dailySnap(1000, 1), PosAsk); !errors.Is(err, ErrPosCurrency) {
		t.Fatalf("a report read in dollars: %v", err)
	}
	for round := range 20 {
		if err := data.SetCountry(ctx, ws, f.actor.ID, "US"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var saved int64
		var keepErr, moveErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			saved, keepErr = f.keep(ws, "Main", dailySnap(int64(2000+round), 1), PosAsk)
		}()
		go func() { defer wg.Done(); moveErr = data.SetCountry(ctx, ws, f.actor.ID, "NP") }()
		wg.Wait()
		switch {
		case keepErr == nil && errors.Is(moveErr, ErrCurrencyFixed):
			if err := f.store.Remove(ctx, ws, f.actor, saved); err != nil {
				t.Fatal(err)
			}
		case errors.Is(keepErr, ErrPosCurrency) && moveErr == nil:
		default:
			t.Fatalf("round %d: keeping %v, moving %v", round, keepErr, moveErr)
		}
	}
}

// The largest report there is: 10,000 rows, each a product of its own.
func TestPosImportLargest(t *testing.T) {
	f := newPosImportFixture(t, "pos-largest")
	rep := posreport.Report{Kind: posreport.ItemSales}
	for n := range 10_000 {
		rep.Lines = append(rep.Lines, posreport.Line{Date: posDay(1 + n%28), Code: fmt.Sprintf("4%011d", n), Name: fmt.Sprintf("Product %d", n), Category: "Grocery", QtyMilli: 1000, NetCents: 199})
	}
	start := time.Now()
	id := f.mustKeep(f.ws.ID, "Main", posreport.Snap(rep), PosAsk)
	saved := time.Since(start)
	f.want(f.ws.ID, 1_990_000, "10,000 rows")
	start = time.Now()
	if err := f.store.Remove(context.Background(), f.ws.ID, f.actor, id); err != nil {
		t.Fatal(err)
	}
	t.Logf("saved in %v, removed in %v", saved, time.Since(start))
	if saved > 10*time.Second {
		t.Errorf("saving took %v", saved)
	}
}

// A corrected report takes a sale off a day: the earlier report's sales for
// that day don't count beside it. The owner sees those days first.
func TestPosImportCorrectedDay(t *testing.T) {
	f := newPosImportFixture(t, "pos-corrected")
	ws := f.ws.ID
	first := f.mustKeep(ws, "Main", dailySnap(1000, 1, 2, 3, 4, 5), PosAsk)
	corrected := posreport.Report{Kind: posreport.ItemSales, From: posDay(1), To: posDay(7)}
	for day, net := range map[int]int64{1: 1000, 2: 1000, 4: 3000} { // the 3rd and the 5th belong to the 4th
		corrected.Lines = append(corrected.Lines, posreport.Line{Date: posDay(day), Name: "Mug", NetCents: net})
	}
	snap := posreport.Snap(corrected)
	snap.Until(posDay(6)) // the 7th isn't over
	var ask *PosOverlapping
	if _, err := f.keep(ws, "Main", snap, PosAsk); !errors.As(err, &ask) || len(ask.SameRegister) != 1 || len(ask.SameRegister[0].Days) != 5 || ask.SameRegister[0].NetCents != 5000 {
		t.Fatalf("days without sales aren't shown: %v %+v", err, ask)
	}
	second := f.mustKeep(ws, "Main", snap, PosReplace, first)
	net, p := f.sales(ws)
	r := p.Registers[0]
	if net != 5000 || len(r.Sales) != 3 || len(r.Quiet) != 3 || len(r.Missing) != 24 || !r.Missing[0].Equal(posDay(7)) || len(p.Counted()) != 1 {
		t.Errorf("after the correction: %d, %+v", net, r)
	}
	// Its last day with sales moved, and only the heading says so.
	if i, _, days, err := f.store.Get(context.Background(), ws, second); err != nil || i.Days != 6 || len(days) != 6 || !i.Last.Equal(posDay(7)) || !i.Through.Equal(posDay(6)) {
		t.Errorf("the correction: %+v %v %v", i, days, err)
	}

	// A day without sales can be filled in without a question, also by a
	// register that is new, and is given back.
	third := f.mustKeep(ws, "Main", dailySnap(70, 3), PosAsk)
	f.want(ws, 5070, "the 3rd again")
	f.mustKeep(ws, "Till", dailySnap(8, 5), PosAsk)
	f.want(ws, 5078, "another register on a day without sales")
	if err := f.store.Remove(context.Background(), ws, f.actor, third); err != nil {
		t.Fatal(err)
	}
	f.want(ws, 5008, "without the 3rd")
	if err := f.store.Remove(context.Background(), ws, f.actor, second); err != nil {
		t.Fatal(err)
	}
	f.want(ws, 5008, "the first report again")
	if _, p := f.sales(ws); len(p.Registers[0].Quiet) != 0 || len(p.Registers[0].Sales) != 5 {
		t.Errorf("the first report's days: %+v", p.Registers[0])
	}
	// A new register whose file is empty on the only shared days may be the
	// same one: ask.
	around := dailySnap(9, 1, 6)
	around.Facts[0].Day = posDay(0)
	around.First = posDay(0)
	if _, err := f.keep(ws, "Shop", around, PosAsk); !errors.As(err, &ask) || len(ask.OtherRegisters) != 2 {
		t.Errorf("a new name around kept days: %v", err)
	}
}

// Deleting the business while its reports are removed: both finish.
func TestPosImportRemoveDuringDelete(t *testing.T) {
	ctx := context.Background()
	for round := range 6 {
		f := newPosImportFixture(t, "pos-remove-delete")
		ws := f.ws.ID
		var ids []int64
		for n := range 10 {
			ids = append(ids, f.mustKeep(ws, "Main", dailySnap(int64(1000+n), 1, 2, 3), PosReplace, ids...))
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, id := range slices.Backward(ids) {
				if err := f.store.Remove(ctx, ws, f.actor, id); err != nil && !errors.Is(err, ErrNotFound) {
					t.Errorf("round %d, removing: %v", round, err)
				}
			}
		}()
		time.Sleep(time.Duration(round) * 2 * time.Millisecond)
		if err := DeleteWorkspace(ctx, f.repos, ws, "owner@example.test"); err != nil {
			t.Errorf("round %d, deleting: %v", round, err)
		}
		wg.Wait()
	}
}

// Every report shares a day with the next one, as an export of yesterday and
// today does. Removing one looks at its own days, not at the whole year.
func TestPosImportRemoveFromChain(t *testing.T) {
	f := newPosImportFixture(t, "pos-chain")
	ctx, ws := context.Background(), f.ws.ID
	if _, err := f.pool.Exec(ctx, `WITH i AS (INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, through_day, by_day, sales_hash, fingerprint, row_count, skipped_count, net_cents, tax_cents, includes_tax, unsure, before_discounts, tax_unclear, created_email)
			SELECT $1, 'Main', 'items', '', '2025-01-01'::date + n, '2025-01-02'::date + n, '2025-01-02'::date + n, true, lpad(to_hex(n), 64, '0'), lpad(to_hex(n), 64, '0'), 1, 0, 0, 0, false, false, false, false, '' FROM generate_series(0, 2000) n RETURNING id, first_day),
		f AS (INSERT INTO pos_import_facts (workspace_id, import_id, position, day, code, name, category, row_count, quantity_milli, net_cents, tax_cents) SELECT $1, id, 1, first_day, '', 'Mug', '', 1, 0, 1, 0 FROM i)
		INSERT INTO pos_import_days (workspace_id, register_key, day, import_id) SELECT $1, 'main', first_day, id FROM i`, ws); err != nil {
		t.Fatal(err)
	}
	var middle int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM pos_imports WHERE workspace_id = $1 AND first_day = '2027-06-01'`, ws).Scan(&middle); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := f.store.Remove(ctx, ws, f.actor, middle); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("removing one of 2,001 reports took %v", took)
	}
}
