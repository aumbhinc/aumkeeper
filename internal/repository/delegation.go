package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/money"

	"github.com/jackc/pgx/v5"
)

// Standing delegation store (#695). Policies are written only through
// owner-checked methods; Decide is the one place an action can be allowed
// and it spends the budget atomically and idempotently per request key.

// DelegationPolicy is one owner-set standing delegation.
type DelegationPolicy struct {
	ID             int
	WorkspaceID    int
	Kind           string
	Scope          string // "" covers every scope of Kind
	PerActionLimit money.Cents
	Budget         money.Cents
	Period         string
	ExpiresAt      time.Time
	CreatedBy      int
	CreatedAt      time.Time
	RevokedAt      *time.Time
	RevokedBy      int
}

// DelegationPolicyInput is what the owner sets.
type DelegationPolicyInput struct {
	Kind           string
	Scope          string
	PerActionLimit money.Cents
	Budget         money.Cents
	Period         string
	ExpiresAt      time.Time
}

// DelegationRequest is one action Aum wants to take on its own. Amount and
// Scope must come from trusted server records, never from model output.
//
// RequestKey identifies one execution of the action, and its decision is
// final. A replay of the key (same actor, kind, scope and amount) returns
// the stored decision, spends nothing and never authorises running the
// action again: Allowed() is false and AlreadyAllowed() tells the caller
// the action was authorised before, so it must not run it a second time.
// An escalated or denied key stays escalated or denied; once the owner has
// changed policy, callers must decide again under a new key.
type DelegationRequest struct {
	Kind       string
	Scope      string
	Amount     money.Cents
	RequestKey string
}

// DelegationDecision is a stored decision.
type DelegationDecision struct {
	ID          int64
	WorkspaceID int
	RequestKey  string
	ActorUserID int
	Kind        string
	Scope       string
	Amount      money.Cents
	Outcome     string
	Reason      string
	PolicyID    int
	PeriodStart *time.Time
	Replays     int
	DecidedAt   time.Time
	// Replayed is true when this call returned an earlier decision.
	Replayed bool
}

// Allowed reports whether this call authorises running the action now,
// without the owner. A replayed decision never does, whatever it said
// the first time.
func (d DelegationDecision) Allowed() bool {
	return d.Outcome == domain.DelegationAllowed && !d.Replayed
}

// AlreadyAllowed reports a replay of a key that was allowed before: the
// action was authorised once already and must not run again.
func (d DelegationDecision) AlreadyAllowed() bool {
	return d.Outcome == domain.DelegationAllowed && d.Replayed
}

// Decision reasons.
const (
	DelegationReasonPolicy         = "policy"
	DelegationReasonNoPolicy       = "no_policy"
	DelegationReasonPaused         = "paused"
	DelegationReasonRevoked        = "revoked"
	DelegationReasonExpired        = "expired"
	DelegationReasonOverLimit      = "over_action_limit"
	DelegationReasonBudget         = "budget_exhausted"
	DelegationReasonHighAuthority  = "high_authority"
	DelegationReasonNotMember      = "not_member"
	DelegationReasonRole           = "role_not_allowed"
	DelegationReasonNotDelegable   = "not_delegable"
	DelegationReasonInvalidAmount  = "invalid_amount"
	DelegationReasonPreflightError = "preflight"
)

var (
	// ErrNotOwner: only a current owner of the workspace may change delegation.
	ErrNotOwner = errors.New("only the owner can change delegation")
	// ErrDelegationKeyReused: a request key came back with different details
	// (actor, kind, scope or amount), or Record met a key that was allowed.
	ErrDelegationKeyReused = errors.New("delegation request key reused for a different action")
	// ErrInvalidDelegation: malformed policy or request.
	ErrInvalidDelegation = errors.New("invalid delegation")
	// ErrHighAuthority: the kind can never be delegated.
	ErrHighAuthority = errors.New("this action always needs the owner's approval")
	// ErrNotDelegable: the kind is not on domain.DelegableKinds.
	ErrNotDelegable = errors.New("this action cannot be delegated")
)

// MaxDelegationLifetime caps how far ahead a policy may expire.
const MaxDelegationLifetime = 366 * 24 * time.Hour

// Delegations stores policies, the pause switch, spending and decisions.
type Delegations struct{ repos *Repositories }

// NewDelegations returns the delegation store.
func NewDelegations(r *Repositories) *Delegations { return &Delegations{repos: r} }

const delegationPolicyColumns = `id, workspace_id, action_kind, scope, per_action_limit_cents, budget_cents, budget_period,
	expires_at, COALESCE(created_by, 0), created_at, revoked_at, COALESCE(revoked_by, 0)`

func scanDelegationPolicy(row pgx.Row) (DelegationPolicy, error) {
	var p DelegationPolicy
	err := row.Scan(&p.ID, &p.WorkspaceID, &p.Kind, &p.Scope, &p.PerActionLimit, &p.Budget, &p.Period,
		&p.ExpiresAt, &p.CreatedBy, &p.CreatedAt, &p.RevokedAt, &p.RevokedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return DelegationPolicy{}, ErrNotFound
	}
	return p, err
}

const delegationDecisionColumns = `id, workspace_id, request_key, COALESCE(actor_user_id, 0), action_kind, scope, amount_cents,
	outcome, reason, COALESCE(policy_id, 0), period_start, replays, decided_at`

func scanDelegationDecision(row pgx.Row) (DelegationDecision, error) {
	var d DelegationDecision
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.RequestKey, &d.ActorUserID, &d.Kind, &d.Scope, &d.Amount,
		&d.Outcome, &d.Reason, &d.PolicyID, &d.PeriodStart, &d.Replays, &d.DecidedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DelegationDecision{}, ErrNotFound
	}
	return d, err
}

func requireOwner(ctx context.Context, tx pgx.Tx, ws, user int) error {
	role, err := memberRole(ctx, tx, ws, user)
	if err != nil {
		return err
	}
	if role != domain.RoleOwner {
		return ErrNotOwner
	}
	return nil
}

func validDelegationScope(s string) bool {
	return len(s) <= 64 && strings.TrimSpace(s) == s
}

// CreatePolicy stores a policy set by the owner, replacing any live policy
// for the same kind and scope. ownerID must be a current owner of ws.
func (s *Delegations) CreatePolicy(ctx context.Context, ws, ownerID int, in DelegationPolicyInput, now time.Time) (DelegationPolicy, error) {
	if domain.IsHighAuthority(in.Kind) {
		return DelegationPolicy{}, ErrHighAuthority
	}
	if domain.ValidDelegationKind(in.Kind) && !domain.IsDelegable(in.Kind) {
		return DelegationPolicy{}, ErrNotDelegable
	}
	if ws <= 0 || ownerID <= 0 || !domain.ValidDelegationKind(in.Kind) || !validDelegationScope(in.Scope) ||
		in.PerActionLimit < 0 || in.Budget < in.PerActionLimit || !domain.ValidDelegationPeriod(in.Period) ||
		!in.ExpiresAt.After(now) || in.ExpiresAt.Sub(now) > MaxDelegationLifetime {
		return DelegationPolicy{}, ErrInvalidDelegation
	}
	tx, err := s.repos.beginAudited(ctx)
	if err != nil {
		return DelegationPolicy{}, err
	}
	defer tx.Rollback(ctx)
	if err := requireOwner(ctx, tx, ws, ownerID); err != nil {
		return DelegationPolicy{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE delegation_policies SET revoked_at = $4, revoked_by = $5
		WHERE workspace_id = $1 AND action_kind = $2 AND scope = $3 AND revoked_at IS NULL`,
		ws, in.Kind, in.Scope, now, ownerID); err != nil {
		return DelegationPolicy{}, err
	}
	p, err := scanDelegationPolicy(tx.QueryRow(ctx, `
		INSERT INTO delegation_policies (workspace_id, action_kind, scope, per_action_limit_cents, budget_cents,
			budget_period, expires_at, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+delegationPolicyColumns,
		ws, in.Kind, in.Scope, in.PerActionLimit, in.Budget, in.Period, in.ExpiresAt, ownerID, now))
	if err != nil {
		return DelegationPolicy{}, err
	}
	return p, tx.Commit(ctx)
}

// RevokePolicy ends a live policy at once. ErrNotFound if it is not live
// in ws.
func (s *Delegations) RevokePolicy(ctx context.Context, ws, ownerID, policyID int, now time.Time) error {
	tx, err := s.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := requireOwner(ctx, tx, ws, ownerID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE delegation_policies SET revoked_at = $3, revoked_by = $4
		WHERE workspace_id = $1 AND id = $2 AND revoked_at IS NULL`, ws, policyID, now, ownerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// SetPaused turns the emergency pause on or off. While paused every
// request is escalated. Once SetPaused(true) returns, no decision still in
// flight can allow (Decide holds the settings row FOR SHARE).
func (s *Delegations) SetPaused(ctx context.Context, ws, ownerID int, paused bool, now time.Time) error {
	tx, err := s.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := requireOwner(ctx, tx, ws, ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO delegation_settings (workspace_id, paused, changed_by, changed_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (workspace_id) DO UPDATE SET paused = EXCLUDED.paused, changed_by = EXCLUDED.changed_by,
			changed_at = EXCLUDED.changed_at`, ws, paused, ownerID, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Paused reports whether ws has paused delegation.
func (s *Delegations) Paused(ctx context.Context, ws int) (bool, error) {
	var paused bool
	err := s.repos.DB.QueryRow(ctx, `SELECT paused FROM delegation_settings WHERE workspace_id = $1`, ws).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return paused, err
}

// Policies lists ws's policies, live and past, newest first. Owner only.
func (s *Delegations) Policies(ctx context.Context, ws, ownerID int) ([]DelegationPolicy, error) {
	rows, err := s.repos.DB.Query(ctx, `SELECT `+delegationPolicyColumns+` FROM delegation_policies p
		WHERE workspace_id = $1 AND EXISTS (SELECT 1 FROM workspace_members m
			WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role = 'owner')
		ORDER BY id DESC`, ws, ownerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DelegationPolicy, error) { return scanDelegationPolicy(r) })
}

// Decisions lists ws's most recent decisions, newest first. Owner only.
func (s *Delegations) Decisions(ctx context.Context, ws, ownerID, limit int) ([]DelegationDecision, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.repos.DB.Query(ctx, `SELECT `+delegationDecisionColumns+` FROM delegation_decisions
		WHERE workspace_id = $1 AND EXISTS (SELECT 1 FROM workspace_members m
			WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role = 'owner')
		ORDER BY id DESC LIMIT $3`, ws, ownerID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DelegationDecision, error) { return scanDelegationDecision(r) })
}

func validDelegationRequest(ws, userID int, req DelegationRequest) bool {
	return ws > 0 && userID > 0 && len(req.RequestKey) >= 1 && len(req.RequestKey) <= 128 &&
		domain.ValidDelegationKind(req.Kind) && validDelegationScope(req.Scope)
}

// Record stores a decision the caller reached before consulting policies:
// an escalation or a denial, never an allowance. A non-member is recorded
// as denied (not_member) whatever outcome was asked for. A replayed key
// returns the earlier escalation or denial; a key that was allowed before
// is ErrDelegationKeyReused, so Record can never hand back an allowance.
func (s *Delegations) Record(ctx context.Context, ws, userID int, req DelegationRequest, outcome, reason string) (DelegationDecision, error) {
	if !validDelegationRequest(ws, userID, req) || reason == "" ||
		(outcome != domain.DelegationEscalated && outcome != domain.DelegationDenied) {
		return DelegationDecision{}, ErrInvalidDelegation
	}
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return DelegationDecision{}, err
	}
	defer tx.Rollback(ctx)
	if d, ok, err := replayDecision(ctx, tx, ws, userID, req); err != nil || ok {
		if err == nil {
			err = recordedReplay(d)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			return DelegationDecision{}, err
		}
		return d, nil
	}
	role, err := memberRole(ctx, tx, ws, userID)
	if err != nil {
		return DelegationDecision{}, err
	}
	if role == "" {
		outcome, reason = domain.DelegationDenied, DelegationReasonNotMember
	}
	d, inserted, err := insertDecision(ctx, tx, ws, userID, req, outcome, reason, 0, nil)
	if err != nil {
		return DelegationDecision{}, err
	}
	if !inserted {
		tx.Rollback(ctx)
		d, err := s.replay(ctx, ws, userID, req)
		if err == nil {
			err = recordedReplay(d)
		}
		if err != nil {
			return DelegationDecision{}, err
		}
		return d, nil
	}
	return d, tx.Commit(ctx)
}

// recordedReplay refuses to let Record return an allowance.
func recordedReplay(d DelegationDecision) error {
	if d.Outcome == domain.DelegationAllowed {
		return ErrDelegationKeyReused
	}
	return nil
}

// memberRole returns userID's role in ws, or "" if not a member. It locks
// the membership row FOR SHARE, so a concurrent demotion or removal waits
// until this transaction's decision is committed.
func memberRole(ctx context.Context, tx pgx.Tx, ws, userID int) (string, error) {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
		ws, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// Decide is the only way an action is allowed without the owner. It looks
// up ws's live policy for the request's kind and scope (an exact scope wins
// over the "" wildcard), checks the pause, revocation, expiry and per-action
// limit, and takes the amount from the period's budget with a conditional
// increment, all in one transaction. Every outcome is stored. A request key
// seen before returns its stored decision with Replayed set: it spends
// nothing and is never Allowed() (see DelegationRequest).
func (s *Delegations) Decide(ctx context.Context, ws, userID int, req DelegationRequest, now time.Time) (DelegationDecision, error) {
	if !validDelegationRequest(ws, userID, req) {
		return DelegationDecision{}, ErrInvalidDelegation
	}
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return DelegationDecision{}, err
	}
	defer tx.Rollback(ctx)
	if d, ok, err := replayDecision(ctx, tx, ws, userID, req); err != nil || ok {
		if err == nil {
			err = tx.Commit(ctx)
		}
		return d, err
	}
	outcome, reason, policyID, period, err := s.evaluate(ctx, tx, ws, userID, req, now)
	if err != nil {
		return DelegationDecision{}, err
	}
	d, inserted, err := insertDecision(ctx, tx, ws, userID, req, outcome, reason, policyID, period)
	if err != nil {
		return DelegationDecision{}, err
	}
	if !inserted {
		// The same key was decided concurrently; undo this spend and
		// return that decision.
		tx.Rollback(ctx)
		return s.replay(ctx, ws, userID, req)
	}
	return d, tx.Commit(ctx)
}

func (s *Delegations) evaluate(ctx context.Context, tx pgx.Tx, ws, userID int, req DelegationRequest, now time.Time) (outcome, reason string, policyID int, period *time.Time, err error) {
	escalate := func(r string, id int) (string, string, int, *time.Time, error) {
		return domain.DelegationEscalated, r, id, nil, nil
	}
	if req.Amount < 0 {
		return domain.DelegationDenied, DelegationReasonInvalidAmount, 0, nil, nil
	}
	if domain.IsHighAuthority(req.Kind) {
		return escalate(DelegationReasonHighAuthority, 0)
	}
	if !domain.IsDelegable(req.Kind) {
		return escalate(DelegationReasonNotDelegable, 0)
	}
	// The stored role decides, not the session's: only a current owner or
	// admin can have an action run on their behalf.
	role, err := memberRole(ctx, tx, ws, userID)
	if err != nil {
		return "", "", 0, nil, err
	}
	if role == "" {
		return domain.DelegationDenied, DelegationReasonNotMember, 0, nil, nil
	}
	if role != domain.RoleOwner && role != domain.RoleAdmin {
		return domain.DelegationDenied, DelegationReasonRole, 0, nil, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO delegation_settings (workspace_id) VALUES ($1) ON CONFLICT DO NOTHING`, ws); err != nil {
		return "", "", 0, nil, err
	}
	var paused bool
	if err := tx.QueryRow(ctx, `SELECT paused FROM delegation_settings WHERE workspace_id = $1 FOR SHARE`, ws).Scan(&paused); err != nil {
		return "", "", 0, nil, err
	}
	if paused {
		return escalate(DelegationReasonPaused, 0)
	}
	// The exact scope first, then the "" wildcard; within each, the live
	// policy, else the newest. So once the owner has set an exact-scope
	// policy, revoking it or letting it expire does not fall back to the
	// wildcard: that scope escalates until a new exact policy is set. The
	// row lock serialises decisions under one policy and makes a
	// concurrent revocation wait or be seen.
	p, err := scanDelegationPolicy(tx.QueryRow(ctx, `SELECT `+delegationPolicyColumns+` FROM delegation_policies
		WHERE workspace_id = $1 AND action_kind = $2 AND (scope = $3 OR scope = '')
		ORDER BY (scope = $3) DESC, (revoked_at IS NULL) DESC, id DESC
		LIMIT 1 FOR UPDATE`, ws, req.Kind, req.Scope))
	if errors.Is(err, ErrNotFound) {
		return escalate(DelegationReasonNoPolicy, 0)
	}
	if err != nil {
		return "", "", 0, nil, err
	}
	switch {
	case p.RevokedAt != nil:
		return escalate(DelegationReasonRevoked, p.ID)
	case !now.Before(p.ExpiresAt):
		return escalate(DelegationReasonExpired, p.ID)
	case req.Amount > p.PerActionLimit:
		return escalate(DelegationReasonOverLimit, p.ID)
	}
	var tz string
	if err := tx.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE id = $1`, ws).Scan(&tz); err != nil {
		return "", "", 0, nil, err
	}
	start := delegationPeriodStart(now, tz, p.Period)
	var spent int64
	err = tx.QueryRow(ctx, `
		INSERT INTO delegation_spend (workspace_id, action_kind, scope, budget_period, period_start, spent_cents)
		SELECT $1::bigint, $2::text, $3::text, $4::text, $5::date, $6::bigint WHERE $6::bigint <= $7::bigint
		ON CONFLICT (workspace_id, action_kind, scope, budget_period, period_start)
		DO UPDATE SET spent_cents = delegation_spend.spent_cents + EXCLUDED.spent_cents
		WHERE delegation_spend.spent_cents + EXCLUDED.spent_cents <= $7::bigint
		RETURNING spent_cents`,
		ws, p.Kind, p.Scope, p.Period, start, req.Amount, p.Budget).Scan(&spent)
	if errors.Is(err, pgx.ErrNoRows) {
		return escalate(DelegationReasonBudget, p.ID)
	}
	if err != nil {
		return "", "", 0, nil, err
	}
	return domain.DelegationAllowed, DelegationReasonPolicy, p.ID, &start, nil
}

// delegationPeriodStart is the first day of the budget period holding now,
// in the workspace's time zone (UTC if unset or unknown). Weeks start on
// Monday.
func delegationPeriodStart(now time.Time, tz, period string) time.Time {
	loc := time.UTC
	if tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	l := now.In(loc)
	day := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case domain.DelegationWeekly:
		return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	case domain.DelegationMonthly:
		return time.Date(l.Year(), l.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return day
}

func insertDecision(ctx context.Context, tx pgx.Tx, ws, userID int, req DelegationRequest, outcome, reason string, policyID int, period *time.Time) (DelegationDecision, bool, error) {
	d, err := scanDelegationDecision(tx.QueryRow(ctx, `
		INSERT INTO delegation_decisions (workspace_id, request_key, actor_user_id, action_kind, scope, amount_cents,
			outcome, reason, policy_id, period_start)
		VALUES ($1, $2, (SELECT id FROM users WHERE id = $3), $4, $5, $6, $7, $8, NULLIF($9, 0), $10)
		ON CONFLICT (workspace_id, request_key) DO NOTHING
		RETURNING `+delegationDecisionColumns,
		ws, req.RequestKey, userID, req.Kind, req.Scope, req.Amount, outcome, reason, policyID, period))
	if errors.Is(err, ErrNotFound) {
		return DelegationDecision{}, false, nil
	}
	return d, err == nil, err
}

// replayDecision returns the stored decision for req's key, counting the
// replay. A key reused by another actor or with different details is an
// error.
func replayDecision(ctx context.Context, tx pgx.Tx, ws, userID int, req DelegationRequest) (DelegationDecision, bool, error) {
	d, err := scanDelegationDecision(tx.QueryRow(ctx, `
		UPDATE delegation_decisions SET replays = replays + 1
		WHERE workspace_id = $1 AND request_key = $2
		RETURNING `+delegationDecisionColumns, ws, req.RequestKey))
	if errors.Is(err, ErrNotFound) {
		return DelegationDecision{}, false, nil
	}
	if err != nil {
		return DelegationDecision{}, false, err
	}
	if d.ActorUserID != userID || d.Kind != req.Kind || d.Scope != req.Scope || d.Amount != req.Amount {
		return DelegationDecision{}, false, ErrDelegationKeyReused
	}
	d.Replayed = true
	return d, true, nil
}

func (s *Delegations) replay(ctx context.Context, ws, userID int, req DelegationRequest) (DelegationDecision, error) {
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return DelegationDecision{}, err
	}
	defer tx.Rollback(ctx)
	d, ok, err := replayDecision(ctx, tx, ws, userID, req)
	if err != nil {
		return DelegationDecision{}, err
	}
	if !ok {
		return DelegationDecision{}, errors.New("delegation decision vanished during replay")
	}
	return d, tx.Commit(ctx)
}
