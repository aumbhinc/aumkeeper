package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrFinanceStale means the settings changed after the page being saved was
// opened. Nothing was saved.
var ErrFinanceStale = errors.New("the financial settings changed in the meantime")

// FinanceRepository reads and writes a business's financial settings
// (#1535). Every write goes through changeFinance, which checks who is
// asking and records each field in business_finance_changes in the same
// transaction. Nothing else may write sales_tax_rate, prices_include_tax,
// tax_name, tax_number or business_finance_settings.
type FinanceRepository struct{ repos *Repositories }

func NewFinanceRepository(r *Repositories) *FinanceRepository { return &FinanceRepository{repos: r} }

// Get reads the settings. A business with no row has the defaults.
func (r *FinanceRepository) Get(ctx context.Context, workspaceID int) (domain.FinanceSettings, error) {
	return readFinance(ctx, r.repos.DB, workspaceID)
}

func readFinance(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID int) (domain.FinanceSettings, error) {
	s := domain.DefaultFinanceSettings()
	var registration, purchase, noTax *string
	var month, day, version *int
	err := db.QueryRow(ctx, `
		SELECT w.country, w.currency, w.time_zone, w.tax_name, w.tax_number, w.sales_tax_rate::float8, w.prices_include_tax,
		       f.tax_registration, f.no_tax_price, f.purchase_tax, f.year_start_month, f.year_start_day,
		       f.version, f.confirmed_at, COALESCE(f.confirmed_label, ''),
		       EXISTS (SELECT 1 FROM storefronts s WHERE s.workspace_id = w.id AND s.enabled)
		FROM workspaces w LEFT JOIN business_finance_settings f ON f.workspace_id = w.id
		WHERE w.id = $1`, workspaceID).Scan(&s.Country, &s.Currency, &s.TimeZone, &s.Name, &s.Number, &s.Rate, &s.Inclusive,
		&registration, &noTax, &purchase, &month, &day, &version, &s.ConfirmedAt, &s.ConfirmedBy, &s.SellsOnline)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, fmt.Errorf("financial settings: %w", err)
	}
	if version != nil {
		s.Registration, s.PurchaseTax, s.NoTaxReduces = *registration, *purchase, *noTax == "reduce"
		s.YearMonth, s.YearDay, s.Version = *month, *day, *version
	}
	return s, nil
}

// Save stores next and confirms the settings as they then stand, if userID
// may change them (otherwise ErrNotFound) and next.Version is still the
// current one (otherwise ErrFinanceStale). Records already made keep what
// they had. Saving the same thing twice is the same as saving it once.
func (r *FinanceRepository) Save(ctx context.Context, workspaceID, userID int, next domain.FinanceSettings) error {
	return changeFinance(ctx, r.repos, workspaceID, userID, true, func(now domain.FinanceSettings) (domain.FinanceSettings, error) {
		if next.Version != now.Version && (now.ConfirmedAt == nil || len(next.Changes(now)) > 0) {
			return now, ErrFinanceStale
		}
		return next, nil
	})
}

// setTaxRate changes the rate alone, as New sale and setup do. The settings
// then wait for someone to confirm them again.
func setTaxRate(ctx context.Context, repos *Repositories, workspaceID, userID int, rate float64) error {
	return changeFinance(ctx, repos, workspaceID, userID, false, func(now domain.FinanceSettings) (domain.FinanceSettings, error) {
		now.Rate = rate
		return now, nil
	})
}

// taxAnsweredSQL is whether the business of workspace $1 has said what tax it
// charges. A rate of 0 alone can mean "none, on purpose" or "never asked"
// (#1459, #1618): confirming the settings, saying the business isn't
// registered, or ever saving a rate, 0 included, is an answer. A rate from
// before the last change of country isn't: that change writes its own row
// after the rate it clears (leaveCountryTax).
const taxAnsweredSQL = `(EXISTS (SELECT 1 FROM business_finance_settings WHERE workspace_id = $1
		AND (confirmed_at IS NOT NULL OR tax_registration = 'not_registered'))
	OR EXISTS (SELECT 1 FROM business_finance_changes WHERE workspace_id = $1 AND field = 'tax_rate'
		AND id > COALESCE((SELECT max(id) FROM business_finance_changes WHERE workspace_id = $1 AND field = 'country'), 0)))`

// TaxAsked reports whether the business still has to say what tax it charges.
func (r *orderRepository) TaxAsked(ctx context.Context, workspaceID int) (bool, error) {
	var asked bool
	err := r.repos.DB.QueryRow(ctx, `
		SELECT sales_tax_rate = 0 AND NOT `+taxAnsweredSQL+` FROM workspaces WHERE id = $1`, workspaceID).Scan(&asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("tax question: %w", err)
	}
	return asked, nil
}

// recordNoTax writes the answer "we charge none" to the history, unless the
// question is answered already. The caller holds the workspace lock, so two
// taps make one record.
func recordNoTax(ctx context.Context, tx pgx.Tx, workspaceID, userID int, email, role string) error {
	var answered bool
	if err := tx.QueryRow(ctx, `SELECT `+taxAnsweredSQL, workspaceID).Scan(&answered); err != nil {
		return fmt.Errorf("tax question: %w", err)
	}
	if answered {
		return nil
	}
	return recordFinanceChange(ctx, tx, workspaceID, userID, email, role,
		domain.FinanceChange{Field: domain.FieldTaxRate, Old: domain.FormatRate(0), New: domain.FormatRate(0)})
}

// leaveCountryTax ends what the business said about tax in the country it is
// leaving: the rate goes to 0, the registration is unknown again and the
// settings wait to be confirmed. The country's own row means there is always
// a record, also when the rate was 0. The caller holds the workspace lock.
func leaveCountryTax(ctx context.Context, tx pgx.Tx, workspaceID, userID int, from, to string) error {
	return changeFinanceTx(ctx, tx, workspaceID, userID, false, func(now domain.FinanceSettings) (domain.FinanceSettings, error) {
		now.Rate, now.Registration = 0, domain.RegistrationUnset
		return now, nil
	}, domain.FinanceChange{Field: domain.FieldCountry, Old: from, New: to})
}

// financeActor is who is changing the settings and their role now, or
// ErrNotFound for someone who may not.
func financeActor(ctx context.Context, tx pgx.Tx, workspaceID, userID int, ownerOnly bool) (email, role string, err error) {
	err = tx.QueryRow(ctx, `
		SELECT u.email, m.role FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2
		  AND (m.role = 'owner' OR (m.role IN ('admin', 'accountant') AND m.finance_settings AND NOT $3))`,
		workspaceID, userID, ownerOnly).Scan(&email, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("who may change settings: %w", err)
	}
	return email, role, nil
}

func recordFinanceChange(ctx context.Context, tx pgx.Tx, workspaceID, userID int, email, role string, c domain.FinanceChange) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO business_finance_changes (workspace_id, actor_user_id, actor_label, actor_role, field, old_value, new_value)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, workspaceID, userID, email, role, c.Field, c.Old, c.New); err != nil {
		return fmt.Errorf("record settings change: %w", err)
	}
	return nil
}

func changeFinance(ctx context.Context, repos *Repositories, workspaceID, userID int, confirm bool,
	edit func(now domain.FinanceSettings) (domain.FinanceSettings, error)) error {
	tx, err := repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The lock holds back sales, invoices (they take FOR UPDATE) and other
	// changes to the settings. What follows reads after it, so it sees the
	// last change and whether the person is still allowed. It is NO KEY
	// UPDATE so that it doesn't stop a transaction that holds an order, such
	// as a cancel, from writing rows that reference the workspace: that pair
	// would deadlock on the records written below.
	if err := tx.QueryRow(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR NO KEY UPDATE`, workspaceID).Scan(new(int)); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	if err := changeFinanceTx(ctx, tx, workspaceID, userID, confirm, edit); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// changeFinanceTx is changeFinance inside the caller's transaction, which
// holds the workspace lock and commits. also is recorded after the change.
func changeFinanceTx(ctx context.Context, tx pgx.Tx, workspaceID, userID int, confirm bool,
	edit func(now domain.FinanceSettings) (domain.FinanceSettings, error), also ...domain.FinanceChange) error {
	email, role, err := financeActor(ctx, tx, workspaceID, userID, false)
	if err != nil {
		return err
	}
	was, err := readFinance(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	next, err := edit(was)
	if err != nil {
		return err
	}
	changes := append(next.Changes(was), also...)
	if len(changes) == 0 && !confirm && next.Rate == 0 {
		// Nothing charged before and nothing now, but someone said so: that
		// answers the tax question (taxAnsweredSQL). The history keeps it once.
		return recordNoTax(ctx, tx, workspaceID, userID, email, role)
	}
	if len(changes) == 0 {
		if !confirm || was.ConfirmedAt != nil && next.Version != was.Version {
			return nil // nothing to do, or the same save again
		}
		changes = []domain.FinanceChange{{Field: domain.FieldConfirmed, New: "yes"}}
	}
	// Records from an earlier release have no name or number of their own:
	// write the old ones onto them before they change.
	if next.Name != was.Name {
		if _, err := tx.Exec(ctx, `UPDATE orders SET tax_name = $2 WHERE workspace_id = $1 AND tax_name IS NULL`,
			workspaceID, currency.TaxFor(was.Country, was.Name, "").Label()); err != nil {
			return fmt.Errorf("keep tax name on orders: %w", err)
		}
	}
	if next.Number != was.Number {
		if _, err := tx.Exec(ctx, `UPDATE invoices SET seller_tax_number = $2 WHERE workspace_id = $1 AND seller_tax_number IS NULL`,
			workspaceID, was.Number); err != nil {
			return fmt.Errorf("keep tax number on invoices: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE workspaces SET tax_name = $2, tax_number = $3, sales_tax_rate = round($4::numeric, 3),
		       prices_include_tax = $5, updated_at = NOW()
		WHERE id = $1`, workspaceID, next.Name, next.Number, next.Rate, next.Inclusive); err != nil {
		return fmt.Errorf("save tax settings: %w", err)
	}
	noTax := "keep"
	if next.NoTaxReduces {
		noTax = "reduce"
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO business_finance_settings (workspace_id, tax_registration, no_tax_price, purchase_tax, year_start_month, year_start_day,
		       confirmed_at, confirmed_by, confirmed_label, version)
		VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $7 THEN NOW() END, CASE WHEN $7 THEN $8::bigint END, CASE WHEN $7 THEN $9 ELSE '' END, 1)
		ON CONFLICT (workspace_id) DO UPDATE SET tax_registration = EXCLUDED.tax_registration, no_tax_price = EXCLUDED.no_tax_price,
		       purchase_tax = EXCLUDED.purchase_tax, year_start_month = EXCLUDED.year_start_month, year_start_day = EXCLUDED.year_start_day,
		       confirmed_at = EXCLUDED.confirmed_at, confirmed_by = EXCLUDED.confirmed_by, confirmed_label = EXCLUDED.confirmed_label,
		       version = business_finance_settings.version + 1, updated_at = NOW()`,
		workspaceID, next.Registration, noTax, next.PurchaseTax, next.YearMonth, next.YearDay, confirm, userID, email); err != nil {
		return fmt.Errorf("save financial settings: %w", err)
	}
	for _, c := range changes {
		if err := recordFinanceChange(ctx, tx, workspaceID, userID, email, role, c); err != nil {
			return err
		}
	}
	return nil
}

// Admins lists the business's admins and accountants and whether each may
// change the settings. Owners always may and are not listed.
func (r *FinanceRepository) Admins(ctx context.Context, workspaceID int) ([]domain.Member, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT u.id, u.email, u.full_name, m.role, m.finance_settings FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.role IN ('admin', 'accountant') ORDER BY m.created_at, u.id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("admins: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Member, error) {
		var m domain.Member
		err := row.Scan(&m.UserID, &m.Email, &m.FullName, &m.Role, &m.Finance)
		return m, err
	})
}

// SetAccess lets an admin or accountant change the settings, or stops them.
// Only an owner may: ErrNotFound for anyone else, or when adminID is
// neither here.
func (r *FinanceRepository) SetAccess(ctx context.Context, workspaceID, ownerID, adminID int, allow bool) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// In step with changeFinance; weaker, so it can't deadlock with the
	// team page, which locks the member before the workspace.
	if err := tx.QueryRow(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR NO KEY UPDATE`, workspaceID).Scan(new(int)); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	email, role, err := financeActor(ctx, tx, workspaceID, ownerID, true)
	if err != nil {
		return err
	}
	var admin string
	var was bool
	err = tx.QueryRow(ctx, `
		SELECT u.email, m.finance_settings FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role IN ('admin', 'accountant') FOR UPDATE OF m`, workspaceID, adminID).Scan(&admin, &was)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock admin: %w", err)
	}
	if was == allow {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE workspace_members SET finance_settings = $3 WHERE workspace_id = $1 AND user_id = $2`,
		workspaceID, adminID, allow); err != nil {
		return fmt.Errorf("set access: %w", err)
	}
	if err := recordFinanceChange(ctx, tx, workspaceID, ownerID, email, role, accessChange(admin, allow)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func accessChange(admin string, allow bool) domain.FinanceChange {
	c := domain.FinanceChange{Field: domain.FieldAllowedAdmin, Old: admin + ": yes", New: admin + ": no"}
	if allow {
		c.Old, c.New = c.New, c.Old
	}
	return c
}

// endFinanceAccess takes the permission from someone who is being removed or
// given another role, and records it, so it can't carry over or come back.
func endFinanceAccess(ctx context.Context, tx pgx.Tx, workspaceID, actorID, userID int) error {
	var admin string
	err := tx.QueryRow(ctx, `
		UPDATE workspace_members m SET finance_settings = FALSE FROM users u
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.finance_settings AND u.id = m.user_id
		RETURNING u.email`, workspaceID, userID).Scan(&admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("end settings access: %w", err)
	}
	var email, role string
	if err := tx.QueryRow(ctx, `SELECT u.email, m.role FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2`, workspaceID, actorID).Scan(&email, &role); err != nil {
		return fmt.Errorf("end settings access: %w", err)
	}
	return recordFinanceChange(ctx, tx, workspaceID, actorID, email, role, accessChange(admin, false))
}

// History lists the most recent changes, newest first.
func (r *FinanceRepository) History(ctx context.Context, workspaceID, limit int) ([]domain.FinanceChange, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, changed_at, actor_label, actor_role, field, old_value, new_value
		FROM business_finance_changes WHERE workspace_id = $1 ORDER BY id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("settings history: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.FinanceChange, error) {
		var c domain.FinanceChange
		err := row.Scan(&c.ID, &c.At, &c.Actor, &c.Role, &c.Field, &c.Old, &c.New)
		return c, err
	})
}
