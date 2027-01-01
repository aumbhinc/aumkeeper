package repository

// One supplier's profile and contacts, the searchable list of suppliers and
// the balances of many at once (#1731). Creating, archiving and the balance
// of one supplier are in purchase_orders.go. Every statement here filters by
// the business.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Kinds of supplier.
const (
	SupplierKindInventory    = "inventory"     // stock for sale
	SupplierKindNonInventory = "non_inventory" // running costs
	SupplierKindBoth         = "both"
)

// ValidSupplierKind reports whether kind is one a supplier can have.
func ValidSupplierKind(kind string) bool {
	return kind == SupplierKindInventory || kind == SupplierKindNonInventory || kind == SupplierKindBoth
}

// Errors the supplier profile returns.
var (
	ErrSupplierKind = errors.New("a supplier is stock for sale, running costs or both")
	ErrContactName  = errors.New("a contact needs a name")
	ErrContactText  = errors.New("a contact field is too long")
)

// GetSupplier reads one supplier, archived or not.
func GetSupplier(ctx context.Context, q poReader, ws int, id int64) (Supplier, error) {
	rows, err := q.Query(ctx, `SELECT `+supplierColumns+` FROM suppliers s WHERE s.workspace_id = $1 AND s.id = $2`, ws, id)
	if err != nil {
		return Supplier{}, fmt.Errorf("read supplier: %w", err)
	}
	s, err := pgx.CollectExactlyOneRow(rows, scanSupplier)
	if errors.Is(err, pgx.ErrNoRows) {
		return Supplier{}, ErrNotFound
	}
	if err != nil {
		return Supplier{}, fmt.Errorf("read supplier: %w", err)
	}
	return s, nil
}

// UpdateSupplier replaces a supplier's details, with the same rules as
// adding one. Owners and admins only.
func UpdateSupplier(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, in SupplierInput, by domain.User) error {
	in = cleanSupplier(in)
	if err := validSupplier(in); err != nil {
		return err
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `
		UPDATE suppliers SET name = $3, contact_name = $4, email = $5, phone = $6, terms = $7, lead_time_days = $8,
		       notes = $9, kind = $10, address = $11, website = $12, account_number = $13
		WHERE workspace_id = $1 AND id = $2`,
		ws, id, in.Name, in.ContactName, in.Email, in.Phone, in.Terms, in.LeadTimeDays, in.Notes,
		in.Kind, in.Address, in.Website, in.AccountNumber)
	if poUnique(err) {
		return ErrSupplierExists
	}
	if err != nil {
		return fmt.Errorf("update supplier: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RestoreSupplier brings an archived supplier back, unless a current one
// has taken its name. Restoring a current supplier changes nothing. Owners
// and admins only.
func RestoreSupplier(ctx context.Context, pool *pgxpool.Pool, ws int, id int64, by domain.User) error {
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `UPDATE suppliers SET archived_at = NULL WHERE workspace_id = $1 AND id = $2`, ws, id)
	if poUnique(err) {
		return ErrSupplierExists
	}
	if err != nil {
		return fmt.Errorf("restore supplier: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- Contacts ----

// SupplierContact is one person at a supplier.
type SupplierContact struct {
	ID    int64
	Name  string
	Role  string // "Sales rep", "Accounts", "Driver", ...
	Phone string
	Email string
	Notes string
}

// SupplierContactInput is the contact form.
type SupplierContactInput struct {
	Name, Role, Phone, Email, Notes string
}

func cleanContact(in SupplierContactInput) (SupplierContactInput, error) {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.Role = strings.Join(strings.Fields(in.Role), " ")
	in.Phone = strings.TrimSpace(in.Phone)
	in.Email = strings.TrimSpace(in.Email)
	in.Notes = strings.TrimSpace(strings.ReplaceAll(in.Notes, "\r\n", "\n"))
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 120:
		return in, ErrContactName
	case utf8.RuneCountInString(in.Role) > 60, utf8.RuneCountInString(in.Phone) > 40,
		utf8.RuneCountInString(in.Email) > 254, utf8.RuneCountInString(in.Notes) > 500:
		return in, ErrContactText
	}
	return in, nil
}

// SupplierContacts lists a supplier's contacts in the order they were added.
func SupplierContacts(ctx context.Context, q poReader, ws int, supplierID int64) ([]SupplierContact, error) {
	rows, err := q.Query(ctx, `
		SELECT id, name, role, phone, email, notes FROM supplier_contacts
		WHERE workspace_id = $1 AND supplier_id = $2 ORDER BY id`, ws, supplierID)
	if err != nil {
		return nil, fmt.Errorf("list contacts: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SupplierContact, error) {
		var c SupplierContact
		err := r.Scan(&c.ID, &c.Name, &c.Role, &c.Phone, &c.Email, &c.Notes)
		return c, err
	})
}

// AddSupplierContact adds a contact. key is the form's one-time key: the
// same form sent twice adds one, and a used key with other details is
// refused with ErrPOKey. Owners and admins only.
func AddSupplierContact(ctx context.Context, pool *pgxpool.Pool, ws int, supplierID int64, in SupplierContactInput, key string, by domain.User) error {
	in, err := cleanContact(in)
	if err != nil {
		return err
	}
	if !validReceiptKey(key) {
		return ErrPOKey
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return err
	}
	if _, err := GetSupplier(ctx, pool, ws, supplierID); err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `
		INSERT INTO supplier_contacts (workspace_id, supplier_id, name, role, phone, email, notes, request_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (workspace_id, request_key) DO NOTHING`,
		ws, supplierID, in.Name, in.Role, in.Phone, in.Email, in.Notes, key)
	if err != nil {
		return fmt.Errorf("add contact: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// The key was used: the same form sent again, or one brought back and
	// filled in differently, which must not be reported as added.
	var same bool
	if err := pool.QueryRow(ctx, `
		SELECT supplier_id = $3 AND name = $4 AND role = $5 AND phone = $6 AND email = $7 AND notes = $8
		FROM supplier_contacts WHERE workspace_id = $1 AND request_key = $2`,
		ws, key, supplierID, in.Name, in.Role, in.Phone, in.Email, in.Notes).Scan(&same); err != nil {
		return fmt.Errorf("read prior contact: %w", err)
	}
	if !same {
		return ErrPOKey
	}
	return nil
}

// UpdateSupplierContact replaces one contact's details. Owners and admins
// only.
func UpdateSupplierContact(ctx context.Context, pool *pgxpool.Pool, ws int, supplierID, contactID int64, in SupplierContactInput, by domain.User) error {
	in, err := cleanContact(in)
	if err != nil {
		return err
	}
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `
		UPDATE supplier_contacts SET name = $4, role = $5, phone = $6, email = $7, notes = $8
		WHERE workspace_id = $1 AND supplier_id = $2 AND id = $3`,
		ws, supplierID, contactID, in.Name, in.Role, in.Phone, in.Email, in.Notes)
	if err != nil {
		return fmt.Errorf("update contact: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RemoveSupplierContact removes one contact of a supplier. Removing it again
// changes nothing. Owners and admins only.
func RemoveSupplierContact(ctx context.Context, pool *pgxpool.Pool, ws int, supplierID, contactID int64, by domain.User) error {
	if err := requireManager(ctx, pool, ws, by.ID); err != nil {
		return err
	}
	if _, err := GetSupplier(ctx, pool, ws, supplierID); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `DELETE FROM supplier_contacts WHERE workspace_id = $1 AND supplier_id = $2 AND id = $3`,
		ws, supplierID, contactID); err != nil {
		return fmt.Errorf("remove contact: %w", err)
	}
	return nil
}

// ---- Balances of many suppliers ----

// SupplierBalancesFor is SupplierBalanceFor for many suppliers at once, in
// the same number of queries however many there are. A supplier with no
// orders or bills, or of another business, has the zero balance.
func SupplierBalancesFor(ctx context.Context, q poReader, ws int, ids []int64) (map[int64]SupplierBalance, error) {
	out := make(map[int64]SupplierBalance, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	// sum adds one total per supplier into the balances.
	sum := func(what, sql string, put func(*SupplierBalance, int64)) error {
		rows, err := q.Query(ctx, sql, ws, ids)
		if err != nil {
			return fmt.Errorf("sum %s: %w", what, err)
		}
		var id, cents int64
		_, err = pgx.ForEachRow(rows, []any{&id, &cents}, func() error {
			b := out[id]
			put(&b, cents)
			out[id] = b
			return nil
		})
		if err != nil {
			return fmt.Errorf("sum %s: %w", what, err)
		}
		return nil
	}
	if err := sum("on order", `
		SELECT o.supplier_id, COALESCE(SUM((l.ordered_units - l.received_units - l.cancelled_units)::bigint * l.unit_cost_cents), 0)::bigint
		FROM purchase_order_lines l
		JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
		WHERE o.workspace_id = $1 AND o.supplier_id = ANY($2::bigint[]) AND o.status IN ('approved', 'sent', 'partly_received')
		GROUP BY o.supplier_id`, func(b *SupplierBalance, c int64) { b.OnOrderCents = c }); err != nil {
		return nil, err
	}
	if err := sum("receipts", `
		SELECT o.supplier_id, COALESCE(SUM((r.pack_cost * 100)::bigint * r.packs), 0)::bigint
		FROM stock_receipts r
		JOIN purchase_order_lines l ON l.workspace_id = r.workspace_id AND l.id = r.po_line_id
		JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
		WHERE o.workspace_id = $1 AND o.supplier_id = ANY($2::bigint[])
		GROUP BY o.supplier_id`, func(b *SupplierBalance, c int64) { b.ReceivedCents = c }); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT b.supplier_id, b.bill_key, b.cents, `+billCostSQL+`
		FROM purchase_order_bills b WHERE b.workspace_id = $1 AND b.supplier_id = ANY($2::bigint[])`, ws, ids)
	if err != nil {
		return nil, fmt.Errorf("read bills: %w", err)
	}
	var id, cents, cost int64
	var key string
	supplierOf, billed, billedCost := map[string]int64{}, map[string]int64{}, map[int64]int64{}
	if _, err := pgx.ForEachRow(rows, []any{&id, &key, &cents, &cost}, func() error {
		supplierOf[key], billed[key] = id, cents
		billedCost[id] += cost
		b := out[id]
		b.BilledCents += cents
		out[id] = b
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read bills: %w", err)
	}
	if len(billed) > 0 {
		open, err := openBillsByKey(ctx, q, ws)
		if err != nil {
			return nil, err
		}
		for key, ob := range open {
			if id, ok := supplierOf[key]; ok {
				b := out[id]
				b.OwedCents += ob.OpenCents
				out[id] = b
			}
		}
	}
	for id, b := range out {
		b.UnbilledReceivedCents = b.ReceivedCents - billedCost[id]
		b.SettledCents = b.BilledCents - b.OwedCents
		out[id] = b
	}
	return out, nil
}

// openBillsByKey is what the books say is still open, by bill.
func openBillsByKey(ctx context.Context, q poReader, ws int) (map[string]accounting.OpenBill, error) {
	asOf, err := openBillsAsOf(ctx, q, ws)
	if err != nil {
		return nil, err
	}
	open, err := accounting.OpenBills(ctx, q, int64(ws), asOf)
	if err != nil {
		return nil, fmt.Errorf("read open bills: %w", err)
	}
	out := make(map[string]accounting.OpenBill, len(open))
	for _, ob := range open {
		out[ob.Key] = ob
	}
	return out, nil
}

// ---- The list of suppliers ----

// SupplierPageSize is how many suppliers one page of the list shows.
const SupplierPageSize = 25

// SupplierFilter narrows and orders the list of suppliers.
type SupplierFilter struct {
	// Search is looked for in the name, the main contact, phone, email and
	// the names of the other contacts.
	Search string
	// Kind keeps suppliers of that kind; stock for sale and running costs
	// each include suppliers that are both.
	Kind string
	// Owed keeps only those something is owed to, archived ones included:
	// money owed is never left out.
	Owed     bool
	Archived bool // the archived ones instead of the current ones
	ByOwed   bool // most owed first, rather than by name
	Page     int  // from 1
}

// SupplierListRow is a supplier with its balance.
type SupplierListRow struct {
	Supplier
	Balance SupplierBalance
}

// SupplierList is one page of the suppliers that match.
type SupplierList struct {
	Rows               []SupplierListRow
	Total, Page, Pages int
}

// SearchSuppliers returns one page of the suppliers that match f, with
// their balances, in a fixed number of queries. A page past the end is the
// last page.
func SearchSuppliers(ctx context.Context, q poReader, ws int, f SupplierFilter) (SupplierList, error) {
	sql := `SELECT ` + supplierColumns + ` FROM suppliers s WHERE s.workspace_id = $1`
	args := []any{ws}
	if f.Archived || !f.Owed {
		args = append(args, f.Archived)
		sql += fmt.Sprintf(" AND (s.archived_at IS NOT NULL) = $%[1]d", len(args))
	}
	if ValidSupplierKind(f.Kind) {
		args = append(args, f.Kind)
		sql += fmt.Sprintf(" AND (s.kind = $%d OR s.kind = 'both')", len(args))
	}
	if term := strings.ToValidUTF8(strings.TrimSpace(strings.ReplaceAll(f.Search, "\x00", "")), ""); term != "" {
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(term)+"%")
		sql += fmt.Sprintf(` AND (s.name ILIKE $%[1]d OR s.contact_name ILIKE $%[1]d OR s.phone ILIKE $%[1]d OR s.email ILIKE $%[1]d
			OR EXISTS (SELECT 1 FROM supplier_contacts c WHERE c.workspace_id = s.workspace_id AND c.supplier_id = s.id AND c.name ILIKE $%[1]d)`, len(args))
		// A phone number is found however it was punctuated.
		if digits := phoneDigits(term); len(digits) >= 4 && strings.Trim(term, "0123456789 +-().") == "" {
			args = append(args, "%"+digits+"%")
			sql += fmt.Sprintf(` OR regexp_replace(s.phone, '[^0-9]', '', 'g') LIKE $%[1]d`, len(args))
		}
		sql += ")"
	}
	rows, err := q.Query(ctx, sql+" ORDER BY lower(s.name), s.id", args...)
	if err != nil {
		return SupplierList{}, fmt.Errorf("search suppliers: %w", err)
	}
	found, err := pgx.CollectRows(rows, scanSupplier)
	if err != nil {
		return SupplierList{}, fmt.Errorf("search suppliers: %w", err)
	}
	all := make([]SupplierListRow, len(found))
	ids := make([]int64, len(found))
	for i, s := range found {
		all[i], ids[i] = SupplierListRow{Supplier: s}, s.ID
	}
	// What is owed comes from the books, so filtering or sorting by it needs
	// every match's balance; otherwise the page's balances are enough.
	balances := func(rows []SupplierListRow, ids []int64) error {
		got, err := SupplierBalancesFor(ctx, q, ws, ids)
		for i := range rows {
			rows[i].Balance = got[rows[i].ID]
		}
		return err
	}
	if f.Owed || f.ByOwed {
		if err := balances(all, ids); err != nil {
			return SupplierList{}, err
		}
		if f.Owed {
			all = slices.DeleteFunc(all, func(r SupplierListRow) bool { return r.Balance.OwedCents <= 0 })
		}
		if f.ByOwed {
			slices.SortStableFunc(all, func(a, b SupplierListRow) int { return cmp.Compare(b.Balance.OwedCents, a.Balance.OwedCents) })
		}
	}
	out := SupplierList{Total: len(all), Pages: max(1, (len(all)+SupplierPageSize-1)/SupplierPageSize)}
	out.Page = min(max(f.Page, 1), out.Pages)
	from := (out.Page - 1) * SupplierPageSize
	out.Rows = all[from:min(from+SupplierPageSize, len(all))]
	if !f.Owed && !f.ByOwed {
		if err := balances(out.Rows, ids[from:from+len(out.Rows)]); err != nil {
			return SupplierList{}, err
		}
	}
	return out, nil
}

// ---- Possible duplicates ----

// SupplierDuplicate is another current supplier that looks like the same one.
type SupplierDuplicate struct {
	Supplier Supplier
	Same     []string // "name", "phone", "email"
}

// companySuffixes are words a business's name ends in that say nothing
// about which business it is.
var companySuffixes = map[string]bool{"inc": true, "llc": true, "co": true, "corp": true, "ltd": true, "company": true}

// supplierNameKey is a name as compared for duplicates: lower case, without
// punctuation or company suffixes, spaces collapsed.
func supplierNameKey(name string) string {
	words := strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), unicode.IsMark(r):
			return unicode.ToLower(r)
		case r == '.' || r == '\'' || r == '’':
			return -1 // "L.L.C." is "llc"
		}
		return ' '
	}, name))
	for len(words) > 1 && companySuffixes[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	return strings.Join(words, " ")
}

// phoneDigits is the digits of a phone number, without the US country code.
func phoneDigits(s string) string {
	d := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	if len(d) == 11 && d[0] == '1' {
		d = d[1:]
	}
	return d
}

// PossibleSupplierDuplicates lists the business's other current suppliers
// whose name, phone number or email is very close to s's. It only reports:
// nothing is merged or refused. A name not saved yet (s has no ID) is never
// its own duplicate: a supplier of exactly that name, whatever its capitals
// and spaces, is the one meant, as SupplierByName finds it.
func PossibleSupplierDuplicates(ctx context.Context, q poReader, ws int, s Supplier) ([]SupplierDuplicate, error) {
	others, err := ListSuppliers(ctx, q, ws, false)
	if err != nil {
		return nil, err
	}
	name, phone, email := supplierNameKey(s.Name), phoneDigits(s.Phone), strings.ToLower(s.Email)
	oneSpaced := func(name string) string { return strings.Join(strings.Fields(name), " ") }
	var out []SupplierDuplicate
	for _, o := range others {
		if o.ID == s.ID || s.ID == 0 && strings.EqualFold(oneSpaced(o.Name), oneSpaced(s.Name)) {
			continue
		}
		var same []string
		if name != "" && supplierNameKey(o.Name) == name {
			same = append(same, "name")
		}
		// Fewer than seven digits is not a phone number to go by.
		if len(phone) >= 7 && phoneDigits(o.Phone) == phone {
			same = append(same, "phone")
		}
		if email != "" && strings.ToLower(o.Email) == email {
			same = append(same, "email")
		}
		if len(same) > 0 {
			out = append(out, SupplierDuplicate{Supplier: o, Same: same})
		}
	}
	return out, nil
}

// ---- One supplier's orders and bills ----

// SupplierOrder is one of a supplier's purchase orders.
type SupplierOrder struct {
	ID           int64
	Number       int
	Status       string
	CreatedAt    time.Time
	OrderedCents int64
	Outstanding  int // stock units still expected
}

// SupplierOrders lists a supplier's purchase orders, newest first.
func SupplierOrders(ctx context.Context, q poReader, ws int, supplierID int64, limit int) ([]SupplierOrder, error) {
	rows, err := q.Query(ctx, `
		SELECT o.id, o.number, o.status, o.created_at,
		       COALESCE(SUM(l.ordered_units::bigint * l.unit_cost_cents), 0)::bigint,
		       COALESCE(SUM(`+poStockOutstandingSQL+`), 0)::int
		FROM purchase_orders o
		LEFT JOIN purchase_order_lines l ON l.workspace_id = o.workspace_id AND l.po_id = o.id
		WHERE o.workspace_id = $1 AND o.supplier_id = $2
		GROUP BY o.id ORDER BY o.id DESC LIMIT $3`, ws, supplierID, limit)
	if err != nil {
		return nil, fmt.Errorf("list supplier orders: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SupplierOrder, error) {
		var o SupplierOrder
		err := r.Scan(&o.ID, &o.Number, &o.Status, &o.CreatedAt, &o.OrderedCents, &o.Outstanding)
		return o, err
	})
}

// SupplierBill is one of a supplier's bills with what is still owed on it.
type SupplierBill struct {
	POID       int64
	PONumber   int
	InvoiceRef string
	Cents      int64
	BilledOn   time.Time
	OwedCents  int64
}

// SupplierBills lists the bills recorded on a supplier's orders, newest
// first.
func SupplierBills(ctx context.Context, q poReader, ws int, supplierID int64) ([]SupplierBill, error) {
	rows, err := q.Query(ctx, `
		SELECT b.po_id, o.number, b.bill_key, b.invoice_ref, b.cents, b.billed_on
		FROM purchase_order_bills b
		JOIN purchase_orders o ON o.workspace_id = b.workspace_id AND o.id = b.po_id
		WHERE b.workspace_id = $1 AND b.supplier_id = $2 ORDER BY b.billed_on DESC, b.id DESC`, ws, supplierID)
	if err != nil {
		return nil, fmt.Errorf("list supplier bills: %w", err)
	}
	var out []SupplierBill
	var keys []string
	var b SupplierBill
	var key string
	if _, err := pgx.ForEachRow(rows, []any{&b.POID, &b.PONumber, &key, &b.InvoiceRef, &b.Cents, &b.BilledOn}, func() error {
		out, keys = append(out, b), append(keys, key)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list supplier bills: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	open, err := openBillsByKey(ctx, q, ws)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].OwedCents = open[keys[i]].OpenCents
	}
	return out, nil
}
