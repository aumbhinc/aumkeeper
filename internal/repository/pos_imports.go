package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/posreport"

	"github.com/jackc/pgx/v5"
)

// Kept reports of another company's register (#1677, slice 2). They are that
// register's record: nothing here reads or writes orders, stock or the books.

// PosImport is one kept report.
type PosImport struct {
	ID          int64
	Register    string
	Kind        posreport.Kind
	FileName    string
	First, Last time.Time // midnight UTC
	Through     time.Time // the last day it speaks for; see posreport.Snapshot
	ByDay       bool
	Rows        int
	Skipped     int
	NetCents    int64
	TaxCents    int64
	StatedCents *int64
	IncludesTax bool
	// What the owner was told when they looked; see posreport.Report.
	Unsure, BeforeDiscounts, TaxUnclear bool
	Cautions                            []string
	By                                  string // email of who kept it
	At                                  time.Time
	// Days is how many days the report speaks for, and Counted for how many
	// of them it still counts: a newer report can have taken the others.
	Days, Counted int

	key string // the register's name in lower case, as Postgres writes it
}

// Report is the kept report as it was read, for Analyze.
func (i PosImport) Report(facts []posreport.Fact) posreport.Report {
	return posreport.Snapshot{Kind: i.Kind, First: i.First, Last: i.Last, Through: i.Through, Facts: facts, IncludesTax: i.IncludesTax, StatedCents: i.StatedCents,
		Unsure: i.Unsure, BeforeDiscounts: i.BeforeDiscounts, TaxUnclear: i.TaxUnclear, Cautions: i.Cautions}.Report()
}

// PosOverlap is a kept report that already counts for days of a new one.
type PosOverlap struct {
	Import PosImport
	Days   []time.Time // the shared days
	// NetCents is what the kept report says for the shared days, or for its
	// whole period when it can't be split.
	NetCents int64
	// Quiet: it has no sales on any of them, so nothing would count twice.
	Quiet bool
	// Products: the kept report names products, so replacing it by totals
	// alone loses them.
	Products bool
}

// PosAnswer is what the owner chose to do about days that are already kept.
type PosAnswer string

const (
	PosAsk     PosAnswer = ""
	PosReplace PosAnswer = "replace" // take the days over, in the same register
	PosBoth    PosAnswer = "both"    // it is another register: count both
)

// PosKeep asks to keep one report.
type PosKeep struct {
	WorkspaceID int
	Actor       domain.User
	Register    string
	FileName    string
	Report      posreport.Snapshot // with First and Last set
	Answer      PosAnswer
	// Known are the imports the owner was shown when they answered. The
	// answer says nothing about any other.
	Known []int64
	// OtherPeriod is the newest report with the same totals for other days
	// that the owner was shown when they said that this one is not it. 0
	// when they said nothing.
	OtherPeriod int64
	// Currency is the one the amounts were read in.
	Currency string
}

// ErrPosCurrency means that the business changed its currency while the
// report was on the page, so its amounts were read in another one.
var ErrPosCurrency = errors.New("the business has another currency now")

// PosKept: these same sales are kept already.
type PosKept struct{ Import PosImport }

func (e *PosKept) Error() string { return "this register report is kept already" }

// PosSameTotals: reports with the same totals are kept for other days. That
// can be another week that sold the same, or the same file with the wrong
// days, and only the owner knows. The newest are first; see SameTotals.
type PosSameTotals struct{ Imports []PosImport }

func (e *PosSameTotals) Error() string { return "the same totals are kept for other days" }

// PosOverlapping: days are kept already and the owner hasn't said, for all of
// these reports, what to do. SameRegister are the ones that would be
// replaced; without any, OtherRegisters are what a new register's name would
// be counted beside.
type PosOverlapping struct{ SameRegister, OtherRegisters []PosOverlap }

func (e *PosOverlapping) Error() string { return "days of this register report are kept already" }

// PosWhole: a kept total for several days can only be replaced whole.
type PosWhole struct{ Import PosImport }

func (e *PosWhole) Error() string { return "a kept total covers more days than this register report" }

type PosImports struct{ repos *Repositories }

func NewPosImports(r *Repositories) *PosImports { return &PosImports{repos: r} }

const posImportColumns = `i.id, i.register, lower(i.register), i.kind, i.file_name, i.first_day, i.last_day, i.through_day, i.by_day, i.row_count, i.skipped_count,
	i.net_cents, i.tax_cents, i.stated_cents, i.includes_tax, i.unsure, i.before_discounts, i.tax_unclear, i.cautions, i.created_email, i.created_at,
	i.through_day - i.first_day + 1,
	(SELECT count(*) FROM pos_import_days d WHERE d.import_id = i.id AND d.workspace_id = i.workspace_id)`

func scanPosImport(row pgx.CollectableRow) (PosImport, error) {
	var i PosImport
	err := row.Scan(&i.ID, &i.Register, &i.key, &i.Kind, &i.FileName, &i.First, &i.Last, &i.Through, &i.ByDay, &i.Rows, &i.Skipped,
		&i.NetCents, &i.TaxCents, &i.StatedCents, &i.IncludesTax, &i.Unsure, &i.BeforeDiscounts, &i.TaxUnclear, &i.Cautions, &i.By, &i.At, &i.Days, &i.Counted)
	return i, err
}

// posDB is a pool or a transaction.
type posDB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func posImports(ctx context.Context, db posDB, where string, args ...any) ([]PosImport, error) {
	rows, err := db.Query(ctx, `SELECT `+posImportColumns+` FROM pos_imports i `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanPosImport)
}

// Registers are the names the business has used, the latest first.
func (s *PosImports) Registers(ctx context.Context, ws int) ([]string, error) {
	rows, err := s.repos.DB.Query(ctx, `SELECT min(register) FROM pos_imports WHERE workspace_id = $1 GROUP BY lower(register) ORDER BY max(id) DESC`, ws)
	if err != nil {
		return nil, fmt.Errorf("register names: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Same is the kept report with the same sales, nil when there is none.
func (s *PosImports) Same(ctx context.Context, ws int, fingerprint string) (*PosImport, error) {
	found, err := posImports(ctx, s.repos.DB, `WHERE i.workspace_id = $1 AND i.fingerprint = $2`, ws, fingerprint)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

// PosSameShown is how many reports with the same totals are shown.
const PosSameShown = 3

// SameTotals are the newest kept reports with the same sales, however they
// were read and for any days. It returns one more than PosSameShown when
// there are more.
func (s *PosImports) SameTotals(ctx context.Context, ws int, sales string) ([]PosImport, error) {
	return posSameTotals(ctx, s.repos.DB, ws, sales, nil, nil)
}

// posSameTotals leaves out the reports for any day from first to last.
func posSameTotals(ctx context.Context, db posDB, ws int, sales string, first, last *time.Time) ([]PosImport, error) {
	found, err := posImports(ctx, db, `WHERE i.workspace_id = $1 AND i.sales_hash = $2 AND ($3::date IS NULL OR i.first_day > $4::date OR i.last_day < $3::date)
		ORDER BY i.id DESC LIMIT $5`, ws, sales, first, last, PosSameShown+1)
	if err != nil {
		return nil, fmt.Errorf("register reports with the same totals: %w", err)
	}
	return found, nil
}

// Overlaps are the kept reports of any register that count for these days,
// the oldest day first.
func (s *PosImports) Overlaps(ctx context.Context, ws int, days []time.Time) ([]PosOverlap, error) {
	return posOverlaps(ctx, s.repos.DB, ws, days)
}

func posOverlaps(ctx context.Context, db posDB, ws int, days []time.Time) ([]PosOverlap, error) {
	if len(days) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `SELECT import_id, day FROM pos_import_days WHERE workspace_id = $1 AND day = ANY($2::date[]) ORDER BY day, import_id`, ws, days)
	if err != nil {
		return nil, fmt.Errorf("kept register days: %w", err)
	}
	shared := map[int64][]time.Time{}
	var ids []int64
	var id int64
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &day}, func() error {
		if shared[id] == nil {
			ids = append(ids, id)
		}
		shared[id] = append(shared[id], day)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("kept register days: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	imports, err := posImports(ctx, db, `WHERE i.workspace_id = $1 AND i.id = ANY($2)`, ws, ids)
	if err != nil {
		return nil, fmt.Errorf("kept register reports: %w", err)
	}
	named, net, sold := map[int64]bool{}, map[int64]int64{}, map[int64]bool{}
	rows, err = db.Query(ctx, `SELECT f.import_id, bool_or(f.name <> '' OR f.code <> ''), COALESCE(sum(f.net_cents) FILTER (WHERE d.day IS NOT NULL OR f.day IS NULL), 0)::bigint, bool_or(d.day IS NOT NULL OR f.day IS NULL)
		FROM pos_import_facts f LEFT JOIN pos_import_days d ON d.workspace_id = $1 AND d.import_id = f.import_id AND d.day = f.day AND d.day = ANY($3::date[])
		WHERE f.workspace_id = $1 AND f.import_id = ANY($2) GROUP BY f.import_id`, ws, ids, days)
	if err != nil {
		return nil, fmt.Errorf("kept register sales: %w", err)
	}
	var products, sells bool
	var cents int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &products, &cents, &sells}, func() error {
		named[id], net[id], sold[id] = products, cents, sells
		return nil
	}); err != nil {
		return nil, fmt.Errorf("kept register sales: %w", err)
	}
	var out []PosOverlap
	for _, id := range ids {
		if at := slices.IndexFunc(imports, func(i PosImport) bool { return i.ID == id }); at >= 0 {
			out = append(out, PosOverlap{Import: imports[at], Days: shared[id], NetCents: net[id], Quiet: !sold[id], Products: named[id]})
		}
	}
	return out, nil
}

// lockPosImports lets one person at a time change a business's kept reports,
// and returns the business's currency. The key share comes before any other
// row: it holds back a change of currency, and a deletion of the business
// waits for it instead of meeting this halfway in a deadlock. ErrNotFound
// when the business was deleted.
func lockPosImports(ctx context.Context, tx pgx.Tx, ws int) (currency string, err error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('pos_imports:' || $1::bigint::text, 0))`, ws); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1 FOR KEY SHARE`, ws).Scan(&currency)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return currency, err
}

func auditPosImport(ctx context.Context, tx pgx.Tx, ws int, actor domain.User, id int64, action, what string) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_events (workspace_id, actor_user_id, actor_label, subject, subject_id, action, fields)
		VALUES ($1, $2, $3, 'register report', $4, $5, ARRAY[$6::text])`, ws, actor.ID, actor.Email, id, action, what)
	return err
}

func posPeriod(first, last time.Time) string {
	if first.Equal(last) {
		return first.Format(time.DateOnly)
	}
	return first.Format(time.DateOnly) + " to " + last.Format(time.DateOnly)
}

func dayCount(n int) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

// Keep saves a report. It is a *PosKept, *PosSameTotals, *PosOverlapping or *PosWhole error,
// with nothing saved, when the owner has to decide something first.
func (s *PosImports) Keep(ctx context.Context, k PosKeep) (int64, error) {
	days := k.Report.Days()
	if k.WorkspaceID <= 0 || k.Register == "" || len(k.Report.Facts) == 0 || len(days) == 0 {
		return 0, errors.New("keep register report: no business, register, sales or days")
	}
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("keep register report: %w", err)
	}
	defer tx.Rollback(ctx)
	id, err := keepPosImport(ctx, tx, k, days)
	var kept *PosKept
	var totals *PosSameTotals
	var overlapping *PosOverlapping
	var whole *PosWhole
	if errors.Is(err, ErrPosCurrency) || errors.As(err, &kept) || errors.As(err, &totals) || errors.As(err, &overlapping) || errors.As(err, &whole) {
		return 0, err
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("keep register report: %w", err)
	}
	return id, nil
}

func keepPosImport(ctx context.Context, tx pgx.Tx, k PosKeep, days []time.Time) (int64, error) {
	ws, rep := k.WorkspaceID, k.Report
	currency, err := lockPosImports(ctx, tx, ws)
	if err != nil {
		return 0, err
	}
	if currency != k.Currency {
		return 0, ErrPosCurrency
	}
	// The same sales for the same days under another register's name would be
	// counted twice, however they were read. In the same register a better
	// reading replaces the days. Days that the owner gave can be wrong, so
	// the same reading for some of the same days is the same report.
	same, err := posImports(ctx, tx, `WHERE i.workspace_id = $1 AND (i.fingerprint = $2 OR i.sales_hash = $3 AND i.first_day <= $6 AND i.last_day >= $5
			AND (lower(i.register) <> lower($4::text) OR $7 AND i.kind = $8 AND i.includes_tax = $9 AND i.unsure = $10 AND i.before_discounts = $11 AND i.tax_unclear = $12))
		ORDER BY i.fingerprint = $2 DESC, i.id LIMIT 1`, ws, rep.Fingerprint, rep.Sales, k.Register, rep.First, rep.Last,
		rep.OwnerDays, string(rep.Kind), rep.IncludesTax, rep.Unsure, rep.BeforeDiscounts, rep.TaxUnclear)
	if err != nil {
		return 0, err
	}
	if len(same) > 0 {
		return 0, &PosKept{same[0]}
	}
	totals, err := posSameTotals(ctx, tx, ws, rep.Sales, &rep.First, &rep.Last)
	if err != nil {
		return 0, err
	}
	if len(totals) > 0 && totals[0].ID > k.OtherPeriod {
		return 0, &PosSameTotals{totals}
	}

	// A name in other capitals is the same register, spelled as before.
	var key string
	var known bool
	if err := tx.QueryRow(ctx, `SELECT lower($2::text), COALESCE((SELECT register FROM pos_imports WHERE workspace_id = $1 AND lower(register) = lower($2::text) ORDER BY id LIMIT 1), $2::text),
		EXISTS (SELECT 1 FROM pos_imports WHERE workspace_id = $1 AND lower(register) = lower($2::text))`, ws, k.Register).Scan(&key, &k.Register, &known); err != nil {
		return 0, err
	}
	overlaps, err := posOverlaps(ctx, tx, ws, days)
	if err != nil {
		return 0, err
	}
	var ask PosOverlapping
	shown := true
	for _, o := range overlaps {
		if o.Quiet {
			continue // the days change hands, and no sale is lost or doubled
		}
		if o.Import.key == key {
			ask.SameRegister = append(ask.SameRegister, o)
		} else {
			ask.OtherRegisters = append(ask.OtherRegisters, o)
		}
	}
	must, answer := ask.SameRegister, PosReplace
	if len(must) == 0 && !known {
		// The same register under a new name would be counted twice.
		must, answer = ask.OtherRegisters, PosBoth
	}
	for _, o := range must {
		shown = shown && slices.Contains(k.Known, o.Import.ID)
		if answer == PosReplace && !o.Import.ByDay && len(o.Days) < o.Import.Counted {
			return 0, &PosWhole{o.Import}
		}
	}
	if len(must) > 0 && (k.Answer != answer || !shown) {
		return 0, &ask
	}
	if len(ask.SameRegister) == 0 && len(ask.OtherRegisters) > 0 && k.Answer == PosReplace {
		return 0, &ask // they meant to replace, and this name has nothing to replace
	}

	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, by_day, fingerprint,
			row_count, skipped_count, net_cents, tax_cents, stated_cents, includes_tax, created_email,
			sales_hash, unsure, before_discounts, tax_unclear, cautions, through_day)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, COALESCE($20::text[], '{}'), $21) RETURNING id`,
		ws, k.Register, string(rep.Kind), k.FileName, rep.First, rep.Last, rep.ByDay, rep.Fingerprint,
		rep.Rows, rep.Skipped, rep.NetCents, rep.TaxCents, rep.StatedCents, rep.IncludesTax, k.Actor.Email,
		rep.Sales, rep.Unsure, rep.BeforeDiscounts, rep.TaxUnclear, rep.Cautions, rep.End()).Scan(&id); err != nil {
		return 0, err
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"pos_import_facts"},
		[]string{"import_id", "position", "workspace_id", "day", "code", "name", "category", "row_count", "quantity_milli", "net_cents", "tax_cents", "cost_cents"},
		pgx.CopyFromSlice(len(rep.Facts), func(n int) ([]any, error) {
			f := rep.Facts[n]
			var day *time.Time
			if rep.ByDay {
				day = &f.Day
			}
			return []any{id, n + 1, ws, day, f.Code, f.Name, f.Category, f.Rows, f.QtyMilli, f.NetCents, f.TaxCents, f.CostCents}, nil
		})); err != nil {
		return 0, err
	}
	// The earlier reports keep their rows, so that removing this one can
	// give the days back.
	replaced, err := tx.Exec(ctx, `DELETE FROM pos_import_days WHERE workspace_id = $1 AND register_key = $2 AND day = ANY($3::date[])`, ws, key, days)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pos_import_days (workspace_id, register_key, day, import_id) SELECT $1, $2, day, $4 FROM unnest($3::date[]) AS day`, ws, key, days, id); err != nil {
		return 0, err
	}
	what := "kept " + k.Register + ", " + posPeriod(rep.First, rep.Last)
	if n := replaced.RowsAffected(); n > 0 {
		what += ", replacing " + dayCount(int(n))
	}
	return id, auditPosImport(ctx, tx, ws, k.Actor, id, "insert", what)
}

// List returns a page of kept reports, the latest kept first, and whether
// there are older ones. before is the last id of the page above, or 0.
func (s *PosImports) List(ctx context.Context, ws int, before int64, limit int) (list []PosImport, more bool, err error) {
	list, err = posImports(ctx, s.repos.DB, `WHERE i.workspace_id = $1 AND ($2::bigint = 0 OR i.id < $2) ORDER BY i.id DESC LIMIT $3`, ws, before, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("kept register reports: %w", err)
	}
	if len(list) > limit {
		return list[:limit], true, nil
	}
	return list, false, nil
}

// Get returns one kept report with its facts and the days it still counts
// for. ErrNotFound when the business has none with that id.
func (s *PosImports) Get(ctx context.Context, ws int, id int64) (PosImport, []posreport.Fact, []time.Time, error) {
	fail := func(err error) (PosImport, []posreport.Fact, []time.Time, error) {
		return PosImport{}, nil, nil, fmt.Errorf("kept register report: %w", err)
	}
	found, err := posImports(ctx, s.repos.DB, `WHERE i.workspace_id = $1 AND i.id = $2`, ws, id)
	if err != nil {
		return fail(err)
	}
	if len(found) == 0 {
		return PosImport{}, nil, nil, ErrNotFound
	}
	rows, err := s.repos.DB.Query(ctx, `SELECT day, code, name, category, row_count, quantity_milli, net_cents, tax_cents, cost_cents
		FROM pos_import_facts WHERE workspace_id = $1 AND import_id = $2 ORDER BY position`, ws, id)
	if err != nil {
		return fail(err)
	}
	facts, err := pgx.CollectRows(rows, scanPosFact)
	if err != nil {
		return fail(err)
	}
	rows, err = s.repos.DB.Query(ctx, `SELECT day FROM pos_import_days WHERE workspace_id = $1 AND import_id = $2 ORDER BY day`, ws, id)
	if err != nil {
		return fail(err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return fail(err)
	}
	return found[0], facts, days, nil
}

func scanPosFact(row pgx.CollectableRow) (posreport.Fact, error) {
	var f posreport.Fact
	var day *time.Time
	err := row.Scan(&day, &f.Code, &f.Name, &f.Category, &f.Rows, &f.QtyMilli, &f.NetCents, &f.TaxCents, &f.CostCents)
	if day != nil {
		f.Day = *day
	}
	return f, err
}

// Remove deletes one kept report. The days go back to what the other reports
// of that register say, so removing a report undoes keeping it. ErrNotFound when the business has none with that id.
func (s *PosImports) Remove(ctx context.Context, ws int, actor domain.User, id int64) error {
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("remove register report: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := removePosImport(ctx, tx, ws, actor, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}
		return fmt.Errorf("remove register report: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("remove register report: %w", err)
	}
	return nil
}

func removePosImport(ctx context.Context, tx pgx.Tx, ws int, actor domain.User, id int64) error {
	if _, err := lockPosImports(ctx, tx, ws); err != nil {
		return err
	}
	var register, key string
	var first, last, through time.Time
	err := tx.QueryRow(ctx, `SELECT register, lower(register), first_day, last_day, through_day FROM pos_imports WHERE workspace_id = $1 AND id = $2`, ws, id).Scan(&register, &key, &first, &last, &through)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pos_imports WHERE workspace_id = $1 AND id = $2`, ws, id); err != nil {
		return err
	}
	back, err := settlePosDays(ctx, tx, ws, key, first, through)
	if err != nil {
		return err
	}
	what := "removed " + register + ", " + posPeriod(first, last)
	if back > 0 {
		what += ", giving " + dayCount(back) + " back to earlier reports"
	}
	return auditPosImport(ctx, tx, ws, actor, id, "delete", what)
}

// settlePosDays works out again which report counts for each day of a
// register, from first to last: the newest one that speaks for the day, but a
// total for several days for all of them or none. So days hang together only
// through totals, and the stretch grows to hold each total that touches it
// whole. The answer depends only on the reports that are left, so removing
// one is exactly as if it had never been kept. It returns how many days went
// to another report.
func settlePosDays(ctx context.Context, tx pgx.Tx, ws int, key string, first, last time.Time) (moved int, err error) {
	for {
		from, to := first, last
		if err := tx.QueryRow(ctx, `SELECT LEAST($3::date, min(first_day)), GREATEST($4::date, max(last_day)) FROM pos_imports
			WHERE workspace_id = $1 AND lower(register) = $2 AND NOT by_day AND first_day <= $4 AND last_day >= $3`, ws, key, from, to).Scan(&first, &last); err != nil {
			return 0, err
		}
		if first.Equal(from) && last.Equal(to) {
			break
		}
	}
	rows, err := tx.Query(ctx, `DELETE FROM pos_import_days WHERE workspace_id = $1 AND register_key = $2 AND day BETWEEN $3 AND $4 RETURNING day, import_id`, ws, key, first, last)
	if err != nil {
		return 0, err
	}
	before := map[time.Time]int64{}
	var id int64
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&day, &id}, func() error { before[day] = id; return nil }); err != nil {
		return 0, err
	}
	type report struct {
		id          int64
		byDay       bool
		first, last time.Time
	}
	rows, err = tx.Query(ctx, `SELECT id, by_day, first_day, through_day FROM pos_imports
		WHERE workspace_id = $1 AND lower(register) = $2 AND first_day <= $4 AND through_day >= $3 ORDER BY id DESC`, ws, key, first, last)
	if err != nil {
		return 0, err
	}
	reports, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (report, error) {
		var r report
		err := row.Scan(&r.id, &r.byDay, &r.first, &r.last)
		return r, err
	})
	if err != nil {
		return 0, err
	}
	taken := map[time.Time]bool{}
	var days []time.Time
	var ids []int64
	for _, r := range reports {
		if r.first.Before(first) {
			r.first = first
		}
		if r.last.After(last) {
			r.last = last
		}
		var free []time.Time
		all := true
		for d := r.first; !d.After(r.last); d = d.AddDate(0, 0, 1) {
			if taken[d] {
				all = false
			} else {
				free = append(free, d)
			}
		}
		if !r.byDay && !all {
			continue
		}
		for _, d := range free {
			taken[d] = true
			if before[d] != r.id {
				moved++
			}
			days, ids = append(days, d), append(ids, r.id)
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO pos_import_days (workspace_id, register_key, day, import_id) SELECT $1, $2, * FROM unnest($3::date[], $4::bigint[])`, ws, key, days, ids)
	return moved, err
}

// PosPeriodSales are the kept sales of a stretch of days.
type PosPeriodSales struct {
	// Facts are summed over the days and have none. Taxed are those of
	// reports that only have sales with tax in them, so never add the two.
	Facts, Taxed []posreport.Fact
	Registers    []PosRegisterDays
	// Partial are totals for a period that is only partly in these days.
	// They can't be split, so they are in none of the figures.
	Partial []PosImport
}

// Counted are the reports whose sales are in Facts or Taxed.
func (p PosPeriodSales) Counted() []PosImport {
	var out []PosImport
	for _, r := range p.Registers {
		out = append(append(out, r.ByDay...), r.Periods...)
	}
	return out
}

// PosRegisterDays is what one register has for each day.
type PosRegisterDays struct {
	Name string
	// Sales by day, for reports that go by day.
	Sales []PosDay
	// Periods are the totals for several days that are counted.
	Periods []PosImport
	// ByDay are the reports that Sales are from.
	ByDay []PosImport
	// Missing are the days that no kept report speaks for, and Quiet those
	// on which the report that counts has no sales.
	Missing, Quiet []time.Time
}

type PosDay struct {
	Day         time.Time
	NetCents    int64
	IncludesTax bool
	KeptAt      time.Time // when the report it is from was kept
}

// Period sums what counts for from to to, both days included.
func (s *PosImports) Period(ctx context.Context, ws int, from, to time.Time) (PosPeriodSales, error) {
	var out PosPeriodSales
	fail := func(err error) (PosPeriodSales, error) {
		return PosPeriodSales{}, fmt.Errorf("kept register sales: %w", err)
	}
	// One snapshot, or a report kept between two queries would be in half of
	// the figures.
	tx, err := s.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback(ctx)

	at := map[string]int{}
	rows, err := tx.Query(ctx, `SELECT lower(register), min(register) FROM pos_imports WHERE workspace_id = $1 GROUP BY 1 ORDER BY 1`, ws)
	if err != nil {
		return fail(err)
	}
	var key, name string
	if _, err := pgx.ForEachRow(rows, []any{&key, &name}, func() error {
		at[key] = len(out.Registers)
		out.Registers = append(out.Registers, PosRegisterDays{Name: name})
		return nil
	}); err != nil {
		return fail(err)
	}
	reports, err := posImports(ctx, tx, `WHERE i.workspace_id = $1 AND i.first_day <= $3 AND i.last_day >= $2 ORDER BY i.first_day, i.id`, ws, from, to)
	if err != nil {
		return fail(err)
	}
	rows, err = tx.Query(ctx, `SELECT import_id, day FROM pos_import_days WHERE workspace_id = $1 AND day BETWEEN $2 AND $3 ORDER BY day`, ws, from, to)
	if err != nil {
		return fail(err)
	}
	counts := map[int64][]time.Time{}
	var id int64
	var on time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &on}, func() error { counts[id] = append(counts[id], on); return nil }); err != nil {
		return fail(err)
	}
	// The reports whose rows are needed, by id, so that a summary never
	// reads the rows of a whole year.
	byDay := map[int64]PosImport{}
	ids, taxed := []int64{}, []int64{} // nil would be NULL
	for _, p := range reports {
		if len(counts[p.ID]) == 0 {
			continue
		}
		if !p.ByDay && (p.First.Before(from) || p.Last.After(to)) {
			out.Partial = append(out.Partial, p)
			continue
		}
		ids = append(ids, p.ID)
		if p.IncludesTax {
			taxed = append(taxed, p.ID)
		}
		if p.ByDay {
			byDay[p.ID] = p
		} else {
			r := &out.Registers[at[p.key]]
			r.Periods = append(r.Periods, p)
		}
	}

	// Totals have no day, and a report by day counts for its own days only.
	const counted = `
		FROM pos_import_facts f WHERE f.workspace_id = $1 AND f.import_id = ANY($2) AND (f.day IS NULL
			OR (f.import_id, f.day) IN (SELECT import_id, day FROM pos_import_days WHERE workspace_id = $1 AND day BETWEEN $3 AND $4))`
	rows, err = tx.Query(ctx, `SELECT f.import_id = ANY($5::bigint[]) AS with_tax, f.code, f.name, f.category, sum(f.row_count)::bigint, sum(f.quantity_milli)::bigint, sum(f.net_cents)::bigint, sum(f.tax_cents)::bigint, sum(f.cost_cents)::bigint `+counted+`
		GROUP BY with_tax, f.code, f.name, f.category, sign(f.quantity_milli), sign(f.net_cents), f.cost_cents IS NULL
		ORDER BY f.code, f.name, f.category, sign(f.net_cents) DESC, sign(f.quantity_milli) DESC, f.cost_cents IS NULL`, ws, ids, from, to, taxed)
	if err != nil {
		return fail(err)
	}
	var f posreport.Fact
	var withTax bool
	if _, err := pgx.ForEachRow(rows, []any{&withTax, &f.Code, &f.Name, &f.Category, &f.Rows, &f.QtyMilli, &f.NetCents, &f.TaxCents, &f.CostCents}, func() error {
		fact := f
		if f.CostCents != nil {
			cost := *f.CostCents
			fact.CostCents = &cost
		}
		if withTax {
			out.Taxed = append(out.Taxed, fact)
		} else {
			out.Facts = append(out.Facts, fact)
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	rows, err = tx.Query(ctx, `SELECT f.import_id, f.day, sum(f.net_cents)::bigint `+counted+` AND f.day IS NOT NULL GROUP BY 1, 2 ORDER BY 2`, ws, ids, from, to)
	if err != nil {
		return fail(err)
	}
	var cents int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &on, &cents}, func() error {
		p := byDay[id]
		r := &out.Registers[at[p.key]]
		r.Sales = append(r.Sales, PosDay{Day: on, NetCents: cents, IncludesTax: p.IncludesTax, KeptAt: p.At})
		if !slices.ContainsFunc(r.ByDay, func(i PosImport) bool { return i.ID == id }) {
			r.ByDay = append(r.ByDay, p)
		}
		counts[id] = slices.DeleteFunc(counts[id], on.Equal)
		return nil
	}); err != nil {
		return fail(err)
	}
	for _, p := range reports {
		if p.ByDay {
			r := &out.Registers[at[p.key]]
			r.Quiet = append(r.Quiet, counts[p.ID]...)
		}
	}
	rows, err = tx.Query(ctx, `SELECT r.key, asked.on_day FROM (SELECT DISTINCT lower(register) AS key FROM pos_imports WHERE workspace_id = $1) r
		CROSS JOIN (SELECT $2::date + n AS on_day FROM generate_series(0, $3::date - $2::date) AS n) asked
		WHERE NOT EXISTS (SELECT 1 FROM pos_import_days d WHERE d.workspace_id = $1 AND d.register_key = r.key AND d.day = asked.on_day) ORDER BY 1, 2`, ws, from, to)
	if err != nil {
		return fail(err)
	}
	var missing time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key, &missing}, func() error {
		r := &out.Registers[at[key]]
		r.Missing = append(r.Missing, missing)
		return nil
	}); err != nil {
		return fail(err)
	}
	return out, nil
}
