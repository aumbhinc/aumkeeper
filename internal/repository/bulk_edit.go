package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Bulk edits (#1708). A kind of record is one entry in BulkKinds: only the
// fields listed there can be changed in bulk. Leave out fields with rules of
// their own (pay, prices, cost, stock, tax, emails, logins, anything in a
// finished financial record): those keep their own forms and corrections.

// BulkKind is one kind of record that can be changed in bulk. The SQL in it
// is written here and never comes from a request; t is the record's table.
type BulkKind struct {
	Key, Title, Back string // address, page title, the list it belongs to
	One, Many        string
	Fields           []BulkField

	table  string
	name   string // the record's name
	live   string // which records can be chosen
	status string // column with active and inactive, or ""
	stamp  string // ", updated_at = NOW()" where the table has one
}

// BulkField is a field and where it is stored.
type BulkField struct {
	domain.BulkField
	column string
	cast   string // from text to the column's type, or ""
	null   bool   // "" is stored as NULL
	shown  string // what the search reads, where it isn't the value itself
	guard  string // what must hold for the new value %s, or ""
}

var bulkStatus = []domain.BulkOption{{Value: "active", Label: "Active"}, {Value: "inactive", Label: "Inactive"}}

// BulkKinds are the kinds of record, in the order the page lists them.
var BulkKinds = []BulkKind{
	{
		Key: "staff", Title: "Staff", Back: "/staffs", One: "person", Many: "people",
		table: "staff", name: "concat_ws(' ', NULLIF(t.first_name, ''), NULLIF(t.middle_name, ''), NULLIF(t.last_name, ''))",
		live: "TRUE", status: "t.status", stamp: ", updated_at = NOW()",
		Fields: []BulkField{
			{BulkField: domain.BulkField{Key: "role", Label: "Job role", Max: 100}, column: "job_role"},
			{BulkField: domain.BulkField{Key: "status", Label: "Status", Options: bulkStatus}, column: "status"},
		},
	},
	{
		Key: "customers", Title: "Customers", Back: "/customers", One: "customer", Many: "customers",
		table: "customers", name: "COALESCE(NULLIF(btrim(t.first_name || ' ' || t.last_name), ''), t.company)",
		// The walk-in customer takes every quick sale and stays as it is.
		live: "NOT t.is_walk_in", status: "t.status", stamp: ", updated_at = NOW()",
		Fields: []BulkField{
			{BulkField: domain.BulkField{Key: "price-level", Label: "Prices they pay", Options: []domain.BulkOption{
				{Value: domain.PriceLevelRetail, Label: "Retail"}, {Value: domain.PriceLevelWholesale, Label: "Wholesale"}}}, column: "price_level"},
			{BulkField: domain.BulkField{Key: "status", Label: "Status", Options: bulkStatus}, column: "status"},
			{BulkField: domain.BulkField{Key: "city", Label: "City", Max: 200}, column: "city"},
		},
	},
	{
		Key: "suppliers", Title: "Suppliers", Back: "/purchasing", One: "supplier", Many: "suppliers",
		table: "suppliers", name: "t.name", live: "t.archived_at IS NULL",
		Fields: []BulkField{
			{BulkField: domain.BulkField{Key: "terms", Label: "Payment terms", Max: 120}, column: "terms"},
			{BulkField: domain.BulkField{Key: "lead-time", Label: "Days to deliver", Number: true, Max: 365}, column: "lead_time_days", cast: "::int"},
			{BulkField: domain.BulkField{Key: "kind", Label: "What you buy from them", Options: []domain.BulkOption{
				{Value: SupplierKindInventory, Label: "Stock for sale"}, {Value: SupplierKindNonInventory, Label: "Running costs"},
				{Value: SupplierKindBoth, Label: "Both"}}}, column: "kind"},
			{BulkField: domain.BulkField{Key: "address", Label: "Address", Max: 300}, column: "address"},
			{BulkField: domain.BulkField{Key: "website", Label: "Website", Max: 200}, column: "website"},
			{BulkField: domain.BulkField{Key: "account-number", Label: "Your account number with them", Max: 80}, column: "account_number"},
		},
	},
	{
		Key: "tasks", Title: "Tasks", Back: "/tasks", One: "task", Many: "tasks",
		// Finished and cancelled tasks, and ones waiting for a check, stay as
		// they are, as on the task's own page.
		table: "tasks", name: "t.title", live: "t.status IN ('todo', 'in_progress')", stamp: ", updated_at = NOW()",
		Fields: []BulkField{
			{BulkField: domain.BulkField{Key: "person", Label: "Assigned to", People: true, Optional: true}, column: "staff_id", cast: "::bigint", null: true,
				shown: "COALESCE((SELECT concat_ws(' ', NULLIF(p.first_name, ''), NULLIF(p.last_name, '')) FROM staff p WHERE p.id = t.staff_id AND p.workspace_id = t.workspace_id), '')",
				guard: "(%[1]s = '' OR EXISTS (SELECT 1 FROM staff p WHERE p.workspace_id = t.workspace_id AND p.id::text = %[1]s AND COALESCE(NULLIF(p.status, ''), 'active') = 'active'))"},
			{BulkField: domain.BulkField{Key: "priority", Label: "Priority", Options: []domain.BulkOption{
				{Value: "low", Label: "Low"}, {Value: "medium", Label: "Medium"}, {Value: "high", Label: "High"}, {Value: "critical", Label: "Critical"}}}, column: "priority"},
			{BulkField: domain.BulkField{Key: "due", Label: "Due date", Date: true, Optional: true}, column: "due_date", cast: "::date", null: true},
		},
	},
}

// BulkKindOf finds a kind by its address.
func BulkKindOf(key string) (BulkKind, bool) {
	for _, k := range BulkKinds {
		if k.Key == key {
			return k, true
		}
	}
	return BulkKind{}, false
}

// Field finds a field by its key.
func (k BulkKind) Field(key string) (BulkField, bool) {
	for _, f := range k.Fields {
		if f.Key == key {
			return f, true
		}
	}
	return BulkField{}, false
}

// HasStatus reports whether the list can be narrowed to active or inactive.
func (k BulkKind) HasStatus() bool { return k.status != "" }

// Count is a number with the kind's name: "1 person", "12 people".
func (k BulkKind) Count(n int) string {
	if n == 1 {
		return "1 " + k.One
	}
	return strconv.Itoa(n) + " " + k.Many
}

// value reads the field as text; NULL and "" are the same to an owner.
func (f BulkField) value() string { return "COALESCE(t." + f.column + "::text, '')" }

// set is the new value for the column, from the text in col.
func (f BulkField) set(col string) string {
	if f.null {
		col = "NULLIF(" + col + ", '')"
	}
	return col + f.cast
}

// search is what the owner sees of the field, as text.
func (f BulkField) search() string {
	if f.shown != "" {
		return f.shown
	}
	return f.value()
}

// WithPeople fills in the business's staff for the fields that take a
// person: the active ones to choose from, and everyone's name.
func (r *BulkEditRepository) WithPeople(ctx context.Context, ws int, k BulkKind) (BulkKind, error) {
	if !slices.ContainsFunc(k.Fields, func(f BulkField) bool { return f.People }) {
		return k, nil
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id::text, concat_ws(' ', NULLIF(first_name, ''), NULLIF(middle_name, ''), NULLIF(last_name, '')),
		       COALESCE(job_role, ''), COALESCE(email, ''), COALESCE(phone_number, ''),
		       COALESCE(NULLIF(status, ''), 'active') = 'active'
		FROM staff WHERE workspace_id = $1 ORDER BY lower(first_name), lower(last_name), id`, ws)
	if err != nil {
		return k, fmt.Errorf("list staff: %w", err)
	}
	defer rows.Close()
	var people []domain.BulkPerson
	active := map[string]bool{}
	for rows.Next() {
		var p domain.BulkPerson
		var now bool
		if err := rows.Scan(&p.ID, &p.Name, &p.Role, &p.Email, &p.Phone, &now); err != nil {
			return k, fmt.Errorf("list staff: %w", err)
		}
		people, active[p.ID] = append(people, p), now
	}
	if err := rows.Err(); err != nil {
		return k, fmt.Errorf("list staff: %w", err)
	}
	names := domain.BulkNames(people)
	var options []domain.BulkOption
	for _, p := range people {
		if active[p.ID] {
			options = append(options, domain.BulkOption{Value: p.ID, Label: names[p.ID]})
		}
	}
	k.Fields = slices.Clone(k.Fields)
	for i := range k.Fields {
		if k.Fields[i].People {
			k.Fields[i].Options, k.Fields[i].Names = options, names
		}
	}
	return k, nil
}

// BulkFilter narrows the records to choose from.
type BulkFilter struct {
	Search string // in the name or in the field's value
	Status string // "active", "inactive" or "" for both
}

// from is the FROM and WHERE of the records that match, with its arguments.
func (k BulkKind) from(f BulkField, ws int, by BulkFilter) (string, []any) {
	sql, args := "FROM "+k.table+" t WHERE t.workspace_id = $1 AND "+k.live, []any{ws}
	if by.Status != "" && k.status != "" {
		args = append(args, by.Status)
		sql += fmt.Sprintf(" AND %s = $%d", k.status, len(args))
	}
	if q := strings.TrimSpace(by.Search); q != "" {
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)+"%")
		sql += fmt.Sprintf(" AND (%s ILIKE $%d OR %s ILIKE $%d)", k.name, len(args), f.search(), len(args))
	}
	return sql, args
}

// BulkEditRepository keeps and applies bulk edits. Every method takes the
// signed-in workspace and finds only its records.
type BulkEditRepository struct{ repos *Repositories }

func NewBulkEditRepository(r *Repositories) *BulkEditRepository { return &BulkEditRepository{repos: r} }

func scanBulkRecords(rows pgx.Rows) ([]domain.BulkRecord, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.BulkRecord, error) {
		var b domain.BulkRecord
		err := r.Scan(&b.ID, &b.Name, &b.Value)
		return b, err
	})
}

// Records returns one page of the records that match, by name, and how many
// match in all.
func (r *BulkEditRepository) Records(ctx context.Context, ws int, k BulkKind, f BulkField, by BulkFilter, limit, offset int) ([]domain.BulkRecord, int, error) {
	from, args := k.from(f, ws, by)
	var total int
	if err := r.repos.DB.QueryRow(ctx, "SELECT count(*) "+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count records: %w", err)
	}
	rows, err := r.repos.DB.Query(ctx, fmt.Sprintf("SELECT t.id, %s, %s %s ORDER BY lower(%s), t.id LIMIT $%d OFFSET $%d",
		k.name, f.value(), from, k.name, len(args)+1, len(args)+2), append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list records: %w", err)
	}
	out, err := scanBulkRecords(rows)
	if err != nil {
		return nil, 0, fmt.Errorf("list records: %w", err)
	}
	return out, total, nil
}

// Prepare works out what change does to the chosen records and keeps it for
// the owner to check. Nothing in the records changes. With ids nil it takes
// every record that matches by. Ids of another business, and ids that can't
// be chosen, are not counted. Owners and admins only.
func (r *BulkEditRepository) Prepare(ctx context.Context, ws int, k BulkKind, f BulkField, change domain.BulkChange, ids []int64, by BulkFilter, user domain.User) (int64, error) {
	k, err := r.WithPeople(ctx, ws, k)
	if err != nil {
		return 0, err
	}
	f, _ = k.Field(f.Key)
	change, err = change.Check(f.BulkField)
	if err != nil {
		return 0, err
	}
	from, args := k.from(f, ws, by)
	if ids != nil {
		from, args = k.from(f, ws, BulkFilter{})
		args = append(args, ids)
		from += " AND t.id = ANY($2::bigint[])"
	}
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := requireManager(ctx, tx, ws, user.ID); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT t.id, '', %s %s ORDER BY t.id LIMIT %d", f.value(), from, domain.BulkEditMax+1), args...)
	if err != nil {
		return 0, fmt.Errorf("read records: %w", err)
	}
	records, err := scanBulkRecords(rows)
	if err != nil {
		return 0, fmt.Errorf("read records: %w", err)
	}
	switch {
	case len(records) == 0:
		return 0, domain.BulkInputError("Choose at least one " + k.One + ".")
	case len(records) > domain.BulkEditMax:
		return 0, domain.BulkInputError(fmt.Sprintf("That is more than %d %s. Search for some of them and change those first.", domain.BulkEditMax, k.Many))
	}
	var changes [][]any
	tooLong := 0
	for _, rec := range records {
		after, ok := change.After(f.BulkField, rec.Value)
		switch {
		case !ok:
			tooLong++
		case after != rec.Value:
			changes = append(changes, []any{rec.ID, rec.Value, after})
		}
	}
	// Changes nobody applied are of no use after a day.
	if _, err := tx.Exec(ctx, `DELETE FROM bulk_edits WHERE workspace_id = $1 AND status = 'prepared' AND created_at < $2`,
		ws, time.Now().Add(-domain.BulkEditFor)); err != nil {
		return 0, fmt.Errorf("drop old bulk edits: %w", err)
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO bulk_edits (workspace_id, kind, field, action, find_text, new_value, selected, too_long, user_id, user_email)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		ws, k.Key, f.Key, change.Action, change.Find, change.Value, len(records), tooLong, nullIfZero(user.ID), user.Email).Scan(&id); err != nil {
		return 0, fmt.Errorf("save bulk edit: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"bulk_edit_changes"},
		[]string{"bulk_edit_id", "workspace_id", "record_id", "before_value", "after_value"},
		pgx.CopyFromSlice(len(changes), func(i int) ([]any, error) {
			c := changes[i]
			return []any{id, int64(ws), c[0], c[1], c[2]}, nil
		})); err != nil {
		return 0, fmt.Errorf("save bulk edit changes: %w", err)
	}
	return id, tx.Commit(ctx)
}

const bulkEditColumns = `e.id, e.kind, e.field, e.action, e.find_text, e.new_value, e.status, e.selected, e.too_long,
	e.user_email, e.undone_by_email, e.created_at, e.applied_at, e.undone_at,
	n.planned, n.applied, n.unapplied, n.undone, n.undo_left`

// An undone record was applied first, so applied counts it too.
const bulkEditFrom = ` FROM bulk_edits e CROSS JOIN LATERAL (
	SELECT count(*) AS planned,
	       count(*) FILTER (WHERE c.state IN ('applied', 'undone', 'undo_left')) AS applied,
	       count(*) FILTER (WHERE c.state = 'left') AS unapplied,
	       count(*) FILTER (WHERE c.state = 'undone') AS undone,
	       count(*) FILTER (WHERE c.state = 'undo_left') AS undo_left
	FROM bulk_edit_changes c WHERE c.bulk_edit_id = e.id) n `

func scanBulkEdit(row interface{ Scan(...any) error }) (domain.BulkEdit, error) {
	var e domain.BulkEdit
	err := row.Scan(&e.ID, &e.Kind, &e.Field, &e.Change.Action, &e.Change.Find, &e.Change.Value, &e.Status, &e.Selected, &e.TooLong,
		&e.By, &e.UndoneBy, &e.CreatedAt, &e.AppliedAt, &e.UndoneAt,
		&e.Planned, &e.Applied, &e.Left, &e.Undone, &e.UndoLeft)
	return e, err
}

// Get returns a bulk edit and its first records, those left alone first.
func (r *BulkEditRepository) Get(ctx context.Context, ws int, k BulkKind, id int64, limit int) (domain.BulkEdit, []domain.BulkEditLine, error) {
	e, err := scanBulkEdit(r.repos.DB.QueryRow(ctx, `SELECT `+bulkEditColumns+bulkEditFrom+
		`WHERE e.workspace_id = $1 AND e.kind = $2 AND e.id = $3`, ws, k.Key, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return e, nil, ErrNotFound
	}
	if err != nil {
		return e, nil, fmt.Errorf("read bulk edit: %w", err)
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT c.record_id, COALESCE(`+k.name+`, ''), c.before_value, c.after_value, c.state
		FROM bulk_edit_changes c LEFT JOIN `+k.table+` t ON t.workspace_id = c.workspace_id AND t.id = c.record_id
		WHERE c.workspace_id = $1 AND c.bulk_edit_id = $2
		ORDER BY c.state NOT IN ('left', 'undo_left'), lower(`+k.name+`), c.record_id LIMIT $3`, ws, id, limit)
	if err != nil {
		return e, nil, fmt.Errorf("read bulk edit records: %w", err)
	}
	lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.BulkEditLine, error) {
		var l domain.BulkEditLine
		err := row.Scan(&l.RecordID, &l.Name, &l.Before, &l.After, &l.State)
		return l, err
	})
	if err != nil {
		return e, nil, fmt.Errorf("read bulk edit records: %w", err)
	}
	return e, lines, nil
}

// Recent returns the kind's latest bulk edits that were applied.
func (r *BulkEditRepository) Recent(ctx context.Context, ws int, k BulkKind, limit int) ([]domain.BulkEdit, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT `+bulkEditColumns+bulkEditFrom+
		`WHERE e.workspace_id = $1 AND e.kind = $2 AND e.status <> 'prepared' ORDER BY e.id DESC LIMIT $3`, ws, k.Key, limit)
	if err != nil {
		return nil, fmt.Errorf("recent bulk edits: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.BulkEdit, error) { return scanBulkEdit(row) })
	if err != nil {
		return nil, fmt.Errorf("recent bulk edits: %w", err)
	}
	return out, nil
}

// Apply makes a prepared change. A record that no longer has the value the
// owner was shown is left alone. Applying again changes nothing.
func (r *BulkEditRepository) Apply(ctx context.Context, ws int, k BulkKind, id int64, user domain.User) error {
	return r.write(ctx, ws, k, id, user, false)
}

// Undo puts the old values back, except in a record changed since.
// Undoing again changes nothing.
func (r *BulkEditRepository) Undo(ctx context.Context, ws int, k BulkKind, id int64, user domain.User) error {
	return r.write(ctx, ws, k, id, user, true)
}

func (r *BulkEditRepository) write(ctx context.Context, ws int, k BulkKind, id int64, user domain.User, undo bool) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := requireManager(ctx, tx, ws, user.ID); err != nil {
		return err
	}
	// The row lock makes a second tap wait, and then find the work done.
	var field, status string
	var created time.Time
	err = tx.QueryRow(ctx, `SELECT field, status, created_at FROM bulk_edits WHERE workspace_id = $1 AND kind = $2 AND id = $3 FOR UPDATE`,
		ws, k.Key, id).Scan(&field, &status, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock bulk edit: %w", err)
	}
	f, ok := k.Field(field)
	if !ok {
		return ErrNotFound
	}
	from, to, was, done, left := "before_value", "after_value", domain.BulkChangePrepared, domain.BulkChangeApplied, domain.BulkChangeLeft
	finish, finishArgs := `UPDATE bulk_edits SET status = 'applied', applied_at = NOW() WHERE workspace_id = $1 AND id = $2`, []any{ws, id}
	if undo {
		from, to, was, done, left = to, from, domain.BulkChangeApplied, domain.BulkChangeUndone, domain.BulkChangeUndoLeft
		finish = `UPDATE bulk_edits SET status = 'undone', undone_at = NOW(), undone_by_email = $3 WHERE workspace_id = $1 AND id = $2`
		finishArgs = append(finishArgs, user.Email)
	}
	switch {
	case undo && status == domain.BulkUndone, !undo && status != domain.BulkPrepared:
		return nil
	case undo && status != domain.BulkApplied:
		return domain.ErrBulkNotReady
	case !undo && time.Since(created) > domain.BulkEditFor:
		return domain.ErrBulkExpired
	}
	// Records are locked in one order, so two bulk edits can't block each
	// other, and nobody can change one between the check and the write.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM `+k.table+` t WHERE t.workspace_id = $1 AND t.id IN (
			SELECT record_id FROM bulk_edit_changes WHERE workspace_id = $1 AND bulk_edit_id = $2)
		ORDER BY t.id FOR UPDATE`, ws, id); err != nil {
		return fmt.Errorf("lock records: %w", err)
	}
	guard := ""
	if f.guard != "" {
		// Someone set inactive or taken off the staff list since: the
		// record is left alone, when applying and when undoing.
		guard = " AND " + fmt.Sprintf(f.guard, "c."+to)
	}
	rows, err := tx.Query(ctx, `
		UPDATE `+k.table+` t SET `+f.column+` = `+f.set("c."+to)+k.stamp+`
		FROM bulk_edit_changes c
		WHERE c.workspace_id = $1 AND c.bulk_edit_id = $2 AND c.state = $3
		  AND t.workspace_id = $1 AND t.id = c.record_id AND `+k.live+` AND `+f.value()+` = c.`+from+guard+`
		RETURNING t.id`, ws, id, was)
	if err != nil {
		return fmt.Errorf("write bulk edit: %w", err)
	}
	changed, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("write bulk edit: %w", err)
	}
	// The ids go back as a list. Joined in one statement instead, 10,000
	// records took 10 s: Postgres has no statistics for rows this new.
	if _, err := tx.Exec(ctx, `UPDATE bulk_edit_changes SET state = $3 WHERE bulk_edit_id = $1 AND record_id = ANY($2::bigint[])`,
		id, changed, done); err != nil {
		return fmt.Errorf("mark changed records: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE bulk_edit_changes SET state = $3 WHERE bulk_edit_id = $1 AND state = $2`, id, was, left); err != nil {
		return fmt.Errorf("mark records left alone: %w", err)
	}
	if _, err := tx.Exec(ctx, finish, finishArgs...); err != nil {
		return fmt.Errorf("finish bulk edit: %w", err)
	}
	return tx.Commit(ctx)
}
