package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrPricingStep is returned when a step is attempted before the one
	// it depends on, or when the decision does not fit the evidence.
	ErrPricingStep = errors.New("pricing check step is not available yet")
	// ErrPricingDecided is returned when the checks already have a decision;
	// the record stays as it was decided.
	ErrPricingDecided = errors.New("pricing check already has a decision")
)

// PricingCheckDB is the database access pricing checks need.
type PricingCheckDB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// PricingCheck is one set of three checks. Scenario is the snapshot taken
// when the checks started and never changes; PlanPriceCents is the plan's
// price, which changes only on a confirmed update.
type PricingCheck struct {
	ID              int
	CreatedEmail    string
	CreatedAt       time.Time
	Label           string
	Scenario        domain.PricingScenario
	CostsVerifiedAt *time.Time
	CostsNote       string
	TestPriceCents  *int64
	ComparedAt      *time.Time
	Decision        string
	DecisionNote    string
	DecidedAt       *time.Time
	PlanPriceCents  int64
	PlanUpdatedAt   *time.Time
}

const pricingCheckCols = `id, created_email, created_at, label, price_cents, unit_cost_cents, fixed_cents, units,
	costs_verified_at, costs_note, test_price_cents, compared_at, COALESCE(decision, ''), decision_note, decided_at,
	plan_price_cents, plan_updated_at`

func scanPricingCheck(row pgx.Row) (PricingCheck, error) {
	var c PricingCheck
	err := row.Scan(&c.ID, &c.CreatedEmail, &c.CreatedAt, &c.Label, &c.Scenario.PriceCents, &c.Scenario.UnitCostCents,
		&c.Scenario.FixedCents, &c.Scenario.Units, &c.CostsVerifiedAt, &c.CostsNote, &c.TestPriceCents, &c.ComparedAt,
		&c.Decision, &c.DecisionNote, &c.DecidedAt, &c.PlanPriceCents, &c.PlanUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// StartPricingCheck snapshots the scenario into a new set of checks. A
// repeated form (same token) returns the first one instead of a second.
func StartPricingCheck(ctx context.Context, db PricingCheckDB, workspaceID int, s domain.PricingScenario, label, token string, by domain.User) (int, error) {
	if err := s.Validate(); err != nil {
		return 0, err
	}
	var id int
	err := db.QueryRow(ctx, `
		INSERT INTO pricing_checks (workspace_id, created_by, created_email, start_token, label,
			price_cents, unit_cost_cents, fixed_cents, units, plan_price_cents)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $6) RETURNING id`,
		workspaceID, nullIfZero(by.ID), by.Email, token, label,
		s.PriceCents, s.UnitCostCents, s.FixedCents, s.Units).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && token != "" {
		err = db.QueryRow(ctx, `SELECT id FROM pricing_checks WHERE workspace_id = $1 AND start_token = $2`, workspaceID, token).Scan(&id)
	}
	if err != nil {
		return 0, fmt.Errorf("start pricing check: %w", err)
	}
	return id, nil
}

// GetPricingCheck reads one set of checks in workspaceID, or ErrNotFound.
func GetPricingCheck(ctx context.Context, db PricingCheckDB, workspaceID, id int) (PricingCheck, error) {
	return scanPricingCheck(db.QueryRow(ctx, `SELECT `+pricingCheckCols+` FROM pricing_checks WHERE workspace_id = $1 AND id = $2`, workspaceID, id))
}

// RecentPricingChecks lists the newest checks in workspaceID.
func RecentPricingChecks(ctx context.Context, db PricingCheckDB, workspaceID, limit int) ([]PricingCheck, error) {
	rows, err := db.Query(ctx, `SELECT `+pricingCheckCols+` FROM pricing_checks WHERE workspace_id = $1 ORDER BY id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("recent pricing checks: %w", err)
	}
	defer rows.Close()
	var out []PricingCheck
	for rows.Next() {
		c, err := scanPricingCheck(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pricing check: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// pricingStepResult turns "no row changed" into the reason: the checks do
// not exist in this workspace, are already decided, or the step is early.
func pricingStepResult(ctx context.Context, db PricingCheckDB, workspaceID, id int, tag pgconn.CommandTag, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	c, err := GetPricingCheck(ctx, db, workspaceID, id)
	if err != nil {
		return err
	}
	if c.DecidedAt != nil {
		return ErrPricingDecided
	}
	return ErrPricingStep
}

// VerifyPricingCosts records that the member checked the costs. Repeating
// it keeps the first time.
func VerifyPricingCosts(ctx context.Context, db PricingCheckDB, workspaceID, id int, note string) error {
	tag, err := db.Exec(ctx, `UPDATE pricing_checks SET costs_verified_at = COALESCE(costs_verified_at, NOW()), costs_note = $3
		WHERE workspace_id = $1 AND id = $2 AND decided_at IS NULL`, workspaceID, id, note)
	return pricingStepResult(ctx, db, workspaceID, id, tag, err)
}

// SavePricingTest keeps the price being tried. It never touches the
// snapshot or the plan price, and needs verified costs first.
func SavePricingTest(ctx context.Context, db PricingCheckDB, workspaceID, id int, priceCents int64) error {
	if priceCents <= 0 || priceCents > domain.MaxPricingUnitCents {
		return fmt.Errorf("%w: test price must be above $0 and at most $1,000,000", domain.ErrInvalidPricingScenario)
	}
	tag, err := db.Exec(ctx, `UPDATE pricing_checks SET test_price_cents = $3, test_saved_at = NOW(), compared_at = NULL
		WHERE workspace_id = $1 AND id = $2 AND decided_at IS NULL AND costs_verified_at IS NOT NULL`, workspaceID, id, priceCents)
	return pricingStepResult(ctx, db, workspaceID, id, tag, err)
}

// ComparePricingDemand records that the member compared demand with
// break-even. It needs a saved test price; repeating keeps the first time.
func ComparePricingDemand(ctx context.Context, db PricingCheckDB, workspaceID, id int) error {
	tag, err := db.Exec(ctx, `UPDATE pricing_checks SET compared_at = COALESCE(compared_at, NOW())
		WHERE workspace_id = $1 AND id = $2 AND decided_at IS NULL AND test_price_cents IS NOT NULL`, workspaceID, id)
	return pricingStepResult(ctx, db, workspaceID, id, tag, err)
}

// DecidePricing records the decision once. Changing the price needs a
// tested price; every decision needs the demand comparison.
func DecidePricing(ctx context.Context, db PricingCheckDB, workspaceID, id int, decision, note string) error {
	if !domain.ValidPricingDecision(decision) {
		return fmt.Errorf("invalid pricing decision %q", decision)
	}
	tag, err := db.Exec(ctx, `UPDATE pricing_checks SET decision = $3, decision_note = $4, decided_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND decided_at IS NULL AND compared_at IS NOT NULL
		AND ($3 <> 'change' OR test_price_cents IS NOT NULL)`, workspaceID, id, decision, note)
	return pricingStepResult(ctx, db, workspaceID, id, tag, err)
}

// ConfirmPricingPlanUpdate moves the plan price to the tested price. It
// only follows a "change" decision and is a no-op when already applied.
func ConfirmPricingPlanUpdate(ctx context.Context, db PricingCheckDB, workspaceID, id int, by domain.User) error {
	tag, err := db.Exec(ctx, `UPDATE pricing_checks SET plan_price_cents = test_price_cents, plan_updated_at = NOW(), plan_updated_by = $3
		WHERE workspace_id = $1 AND id = $2 AND decision = 'change' AND test_price_cents IS NOT NULL
		AND plan_price_cents <> test_price_cents`, workspaceID, id, nullIfZero(by.ID))
	if err == nil && tag.RowsAffected() == 0 {
		c, gerr := GetPricingCheck(ctx, db, workspaceID, id)
		if gerr != nil {
			return gerr
		}
		if c.Decision == domain.PricingChange && c.TestPriceCents != nil && c.PlanPriceCents == *c.TestPriceCents {
			return nil // already applied
		}
		return ErrPricingStep
	}
	return err
}
