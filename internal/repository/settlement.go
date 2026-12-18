package repository

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5"
)

// Processor settlement and bank deposit matching (#546). Closed periods are
// the books' one lock date (#846, accounting.CloseBooks).
// See internal/accounting/settlement.go for the journals. Every write here
// takes the workspace lock first (the order tender writers use), runs in one
// transaction with its journal, and is idempotent on its reference.
var (
	ErrSettlementRole     = errors.New("only owners and admins can manage settlements")
	ErrSettlementInput    = errors.New("invalid settlement")
	ErrSettlementConflict = errors.New("this settlement was already imported with different amounts")
	ErrSettlementNotFound = errors.New("settlement not found")
	ErrMatchOverpay       = errors.New("deposit is more than the settlement still has to receive")
	ErrMatchConflict      = errors.New("this deposit reference was already matched with different details")
	ErrMatchReason        = errors.New("a manual match or a reversal needs a reason")
	ErrMatchDate          = errors.New("a deposit or its reversal cannot be dated before what it settles or reverses")
	ErrMatchNotFound      = errors.New("deposit match not found")
	// ErrDepositOvermatched: one bank deposit's matches, across every
	// settlement, would add up to more than the deposit itself.
	ErrDepositOvermatched = errors.New("this bank deposit is already matched in full")
	// ErrPeriodClosed is accounting.ErrPeriodClosed: the books have one lock
	// date (#846), and one error for it wherever a posting is refused.
	ErrPeriodClosed = accounting.ErrPeriodClosed
)

var (
	providerPattern  = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)
	referencePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
)

const maxSettlementBatch = 200

// recordedClearing is the account POS journals debit for noncash tenders
// (posAccounts). Settlement clears it.
var recordedClearing = accounting.AccountTemplate{Code: "1141", Name: "Recorded POS noncash tender clearing", Group: 1, NormalSide: "debit"}

type SettlementStore struct{ repos *Repositories }

func NewSettlementStore(repos *Repositories) *SettlementStore { return &SettlementStore{repos: repos} }

// SettlementInput is one processor statement, in cents.
type SettlementInput struct {
	Provider    string
	Reference   string
	SettledOn   time.Time
	GrossCents  int64
	RefundCents int64
	FeeCents    int64
	// NetCents is the net the processor states it will pay out.
	NetCents int64
}

// SettlementResult is the outcome of importing one statement.
type SettlementResult struct {
	ID        int64
	JournalID int64
	// Replayed is true when this statement was imported before, with the
	// same amounts; nothing was written.
	Replayed bool
}

// DepositMatch ties a bank deposit, whole or in part, to a settlement.
type DepositMatch struct {
	SettlementID int64
	// DepositRef is the bank's own reference, kept exactly as given.
	DepositRef  string
	DepositedOn time.Time
	Cents       int64
	// DepositTotalCents is the whole deposit as the bank statement shows
	// it. Zero means this match is the whole deposit. A deposit that pays
	// out several settlements is matched once per settlement, each time with
	// the same total, and its matches can never add up to more than it.
	DepositTotalCents int64
	// BankCode is the bank account: "1110" (default) or "1120".
	BankCode string
	// Manual is set when a person chose this match rather than accepting a
	// suggestion; Reason is then required.
	Manual bool
	Reason string
}

type MatchResult struct {
	ID        int64
	JournalID int64
	Replayed  bool
	// RemainingCents is what the settlement still has to receive.
	RemainingCents int64
}

func calendarDate(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func validDay(t time.Time) bool { return !t.IsZero() && t.Year() >= 2000 && t.Year() <= 9999 }

// requireSettlementManager checks the actor is an owner or admin of the workspace and
// returns their email, holding a share lock on the membership.
func requireSettlementManager(ctx context.Context, tx pgx.Tx, ws, actor int) (string, error) {
	var email string
	err := tx.QueryRow(ctx, `
		SELECT u.email FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role IN ('owner', 'admin')
		FOR SHARE OF m`, ws, actor).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrSettlementRole
	}
	return email, err
}

// checkOpenPeriod refuses a date on or before the books' lock date (#846,
// accounting.CloseBooks). accounting.PostEntry refuses the same date under
// the period lock; checking first gives the caller ErrPeriodClosed before
// any settlement or match row is written. It reads the lock date without
// #846's advisory lock on purpose: PostEntry re-checks under that lock in
// the same transaction, so a close that lands in between is still refused.
func checkOpenPeriod(ctx context.Context, tx pgx.Tx, ws int, day time.Time) error {
	through, closed, err := accounting.LockedThrough(ctx, tx, int64(ws))
	if err != nil {
		return err
	}
	if closed && !day.After(through) {
		return &accounting.PeriodClosedError{ClosedThrough: through, Posting: day}
	}
	return nil
}

func settlementAccounts(ctx context.Context, tx pgx.Tx, ws int, bank string) (accounting.SettlementAccounts, error) {
	templates := append(starterAccounts("1140", bank, "6230"), recordedClearing)
	ids, err := resolveLedgerAccounts(ctx, tx, ws, templates)
	if err != nil {
		return accounting.SettlementAccounts{}, err
	}
	return accounting.SettlementAccounts{Recorded: ids["1141"], InTransit: ids["1140"], Fees: ids["6230"], Bank: ids[bank]}, nil
}

// ImportSettlements imports processor statements atomically: all or none.
// A statement already imported with the same amounts is a replay and
// writes nothing; the same reference with different amounts is
// ErrSettlementConflict and nothing is imported. A stated net that is off
// by even one cent from gross minus refunds minus fee is refused.
func (s *SettlementStore) ImportSettlements(ctx context.Context, ws, actor int, items []SettlementInput) ([]SettlementResult, error) {
	if len(items) == 0 || len(items) > maxSettlementBatch {
		return nil, fmt.Errorf("%w: %d statements", ErrSettlementInput, len(items))
	}
	for i, in := range items {
		if !providerPattern.MatchString(in.Provider) || !referencePattern.MatchString(in.Reference) || !validDay(in.SettledOn) {
			return nil, fmt.Errorf("%w: statement %d has a bad provider, reference or date", ErrSettlementInput, i+1)
		}
	}
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, ws); err != nil {
		return nil, err
	}
	if _, err := requireSettlementManager(ctx, tx, ws, actor); err != nil {
		return nil, err
	}
	accts, err := settlementAccounts(ctx, tx, ws, "1110")
	if err != nil {
		return nil, err
	}
	results := make([]SettlementResult, 0, len(items))
	for i, in := range items {
		res, err := importSettlement(ctx, tx, ws, actor, accts, in)
		if err != nil {
			return nil, fmt.Errorf("statement %d (%s): %w", i+1, in.Reference, err)
		}
		results = append(results, res)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return results, nil
}

func importSettlement(ctx context.Context, tx pgx.Tx, ws, actor int, accts accounting.SettlementAccounts, in SettlementInput) (SettlementResult, error) {
	day := calendarDate(in.SettledOn)
	var stored SettlementInput
	var res SettlementResult
	err := tx.QueryRow(ctx, `
		SELECT id, journal_id, settled_on, gross_cents, refund_cents, fee_cents, net_cents
		FROM processor_settlements WHERE workspace_id = $1 AND provider = $2 AND reference = $3`,
		ws, in.Provider, in.Reference).Scan(&res.ID, &res.JournalID, &stored.SettledOn, &stored.GrossCents, &stored.RefundCents, &stored.FeeCents, &stored.NetCents)
	if err == nil {
		if !stored.SettledOn.Equal(day) || stored.GrossCents != in.GrossCents || stored.RefundCents != in.RefundCents ||
			stored.FeeCents != in.FeeCents || stored.NetCents != in.NetCents {
			return SettlementResult{}, ErrSettlementConflict
		}
		res.Replayed = true
		return res, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return SettlementResult{}, err
	}
	if err := checkOpenPeriod(ctx, tx, ws, day); err != nil {
		return SettlementResult{}, err
	}
	lines, err := accounting.SettlementLines(accts, in.GrossCents, in.RefundCents, in.FeeCents, in.NetCents)
	if err != nil {
		return SettlementResult{}, err
	}
	posted, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: day, SourceKey: "settlement:" + in.Provider + ":" + in.Reference,
		Description: fmt.Sprintf("%s settlement %s", in.Provider, in.Reference), Lines: lines, PostedBy: int64(actor),
	})
	if err != nil {
		return SettlementResult{}, err
	}
	res.JournalID = posted.JournalID
	err = tx.QueryRow(ctx, `
		INSERT INTO processor_settlements (workspace_id, provider, reference, settled_on, gross_cents, refund_cents, fee_cents, net_cents, journal_id, imported_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		ws, in.Provider, in.Reference, day.Format(time.DateOnly), in.GrossCents, in.RefundCents, in.FeeCents, in.NetCents, res.JournalID, actor).Scan(&res.ID)
	return res, err
}

// MatchDeposit ties a bank deposit to a settlement, whole or in part, and
// moves the matched cents from in transit to the bank. The same deposit
// reference on the same settlement is a replay; with different details it
// is ErrMatchConflict. Matched cents never exceed the settlement's net or,
// across all settlements, the bank deposit's total (ErrDepositOvermatched), a
// deposit is never dated before its settlement, and a manual match records
// who chose it and why.
func (s *SettlementStore) MatchDeposit(ctx context.Context, ws, actor int, m DepositMatch) (MatchResult, error) {
	if m.BankCode == "" {
		m.BankCode = "1110"
	}
	if m.DepositTotalCents == 0 {
		m.DepositTotalCents = m.Cents
	}
	if m.SettlementID <= 0 || !referencePattern.MatchString(m.DepositRef) || m.Cents <= 0 || m.Cents > m.DepositTotalCents || !validDay(m.DepositedOn) ||
		(m.BankCode != "1110" && m.BankCode != "1120") || utf8.RuneCountInString(m.Reason) > 500 {
		return MatchResult{}, ErrSettlementInput
	}
	if m.Manual && strings.TrimSpace(m.Reason) == "" {
		return MatchResult{}, ErrMatchReason
	}
	day := calendarDate(m.DepositedOn)
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return MatchResult{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, ws); err != nil {
		return MatchResult{}, err
	}
	email, err := requireSettlementManager(ctx, tx, ws, actor)
	if err != nil {
		return MatchResult{}, err
	}
	var settledOn time.Time
	var net int64
	err = tx.QueryRow(ctx, `SELECT settled_on, net_cents FROM processor_settlements WHERE workspace_id = $1 AND id = $2 FOR UPDATE`,
		ws, m.SettlementID).Scan(&settledOn, &net)
	if errors.Is(err, pgx.ErrNoRows) {
		return MatchResult{}, ErrSettlementNotFound
	}
	if err != nil {
		return MatchResult{}, err
	}
	var matched int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(cents), 0)::bigint FROM bank_deposit_matches
		WHERE workspace_id = $1 AND settlement_id = $2 AND reversed_on IS NULL`, ws, m.SettlementID).Scan(&matched); err != nil {
		return MatchResult{}, err
	}

	// The bank deposit is recorded once per bank account and reference. A
	// later match of the same deposit, to this or another settlement, must
	// state the same date and total.
	var depositID int64
	var depositOn time.Time
	var depositTotal int64
	err = tx.QueryRow(ctx, `
		SELECT id, deposited_on, total_cents FROM bank_deposits
		WHERE workspace_id = $1 AND bank_code = $2 AND deposit_ref = $3 FOR UPDATE`, ws, m.BankCode, m.DepositRef).
		Scan(&depositID, &depositOn, &depositTotal)
	switch {
	case err == nil:
		if !depositOn.Equal(day) || depositTotal != m.DepositTotalCents {
			return MatchResult{}, fmt.Errorf("%w: deposit %s was recorded on %s for %d cents", ErrMatchConflict, m.DepositRef, depositOn.Format(time.DateOnly), depositTotal)
		}
	case errors.Is(err, pgx.ErrNoRows):
		depositID = 0
	default:
		return MatchResult{}, err
	}

	var res MatchResult
	var old struct {
		on       time.Time
		cents    int64
		bank     string
		manual   bool
		reversed *time.Time
	}
	err = tx.QueryRow(ctx, `
		SELECT id, journal_id, deposited_on, cents, bank_code, manual, reversed_on FROM bank_deposit_matches
		WHERE workspace_id = $1 AND settlement_id = $2 AND deposit_ref = $3`, ws, m.SettlementID, m.DepositRef).
		Scan(&res.ID, &res.JournalID, &old.on, &old.cents, &old.bank, &old.manual, &old.reversed)
	if err == nil {
		if old.reversed != nil || !old.on.Equal(day) || old.cents != m.Cents || old.bank != m.BankCode || old.manual != m.Manual {
			return MatchResult{}, ErrMatchConflict
		}
		res.Replayed, res.RemainingCents = true, net-matched
		return res, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return MatchResult{}, err
	}

	if m.Cents > net-matched {
		return MatchResult{}, fmt.Errorf("%w: %d cents offered, %d remaining", ErrMatchOverpay, m.Cents, net-matched)
	}
	if day.Before(settledOn) {
		return MatchResult{}, ErrMatchDate
	}
	if err := checkOpenPeriod(ctx, tx, ws, day); err != nil {
		return MatchResult{}, err
	}
	if depositID == 0 {
		if err := tx.QueryRow(ctx, `
			INSERT INTO bank_deposits (workspace_id, bank_code, deposit_ref, deposited_on, total_cents, recorded_by)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
			ws, m.BankCode, m.DepositRef, day.Format(time.DateOnly), m.DepositTotalCents, actor).Scan(&depositID); err != nil {
			return MatchResult{}, err
		}
	}
	var depositUsed int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(cents), 0)::bigint FROM bank_deposit_matches
		WHERE workspace_id = $1 AND deposit_id = $2 AND reversed_on IS NULL`, ws, depositID).Scan(&depositUsed); err != nil {
		return MatchResult{}, err
	}
	if m.Cents > m.DepositTotalCents-depositUsed {
		return MatchResult{}, fmt.Errorf("%w: %d cents offered, %d of deposit %s left", ErrDepositOvermatched, m.Cents, m.DepositTotalCents-depositUsed, m.DepositRef)
	}
	accts, err := settlementAccounts(ctx, tx, ws, m.BankCode)
	if err != nil {
		return MatchResult{}, err
	}
	lines, err := accounting.DepositLines(accts, m.Cents)
	if err != nil {
		return MatchResult{}, err
	}
	posted, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: day, SourceKey: fmt.Sprintf("settlement-deposit:%d:%s", m.SettlementID, m.DepositRef),
		Description: "Bank deposit " + m.DepositRef, Lines: lines, PostedBy: int64(actor),
	})
	if err != nil {
		return MatchResult{}, err
	}
	res.JournalID = posted.JournalID
	if err := tx.QueryRow(ctx, `
		INSERT INTO bank_deposit_matches (workspace_id, settlement_id, deposit_id, deposit_ref, deposited_on, cents, bank_code, manual, reason, journal_id, matched_by, matched_email)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
		ws, m.SettlementID, depositID, m.DepositRef, day.Format(time.DateOnly), m.Cents, m.BankCode, m.Manual, m.Reason, res.JournalID, actor, email).Scan(&res.ID); err != nil {
		return MatchResult{}, err
	}
	res.RemainingCents = net - matched - m.Cents
	if err := tx.Commit(ctx); err != nil {
		return MatchResult{}, err
	}
	return res, nil
}

// ReverseMatch undoes a wrong match with a reversing journal dated on, not
// by editing the original: the cents go back to in transit and the
// settlement can be matched again under another reference. A repeated
// reversal is a no-op.
func (s *SettlementStore) ReverseMatch(ctx context.Context, ws, actor int, matchID int64, on time.Time, reason string) error {
	if matchID <= 0 || !validDay(on) || utf8.RuneCountInString(reason) > 500 {
		return ErrSettlementInput
	}
	if strings.TrimSpace(reason) == "" {
		return ErrMatchReason
	}
	day := calendarDate(on)
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, ws); err != nil {
		return err
	}
	if _, err := requireSettlementManager(ctx, tx, ws, actor); err != nil {
		return err
	}
	var journalID, settlementID int64
	var depositedOn time.Time
	var reversed *time.Time
	var ref string
	err = tx.QueryRow(ctx, `
		SELECT journal_id, settlement_id, deposited_on, reversed_on, deposit_ref FROM bank_deposit_matches
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, ws, matchID).Scan(&journalID, &settlementID, &depositedOn, &reversed, &ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMatchNotFound
	}
	if err != nil {
		return err
	}
	if reversed != nil {
		return nil
	}
	if day.Before(depositedOn) {
		return ErrMatchDate
	}
	if err := checkOpenPeriod(ctx, tx, ws, day); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT account_id, debit_cents, credit_cents FROM accounting_lines WHERE workspace_id = $1 AND journal_id = $2`, ws, journalID)
	if err != nil {
		return err
	}
	original, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (accounting.Line, error) {
		var l accounting.Line
		err := r.Scan(&l.AccountID, &l.DebitCents, &l.CreditCents)
		return l, err
	})
	if err != nil {
		return err
	}
	posted, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: day, SourceKey: fmt.Sprintf("settlement-deposit-reversal:%d", matchID),
		Description: "Reversal of bank deposit match " + ref, Lines: accounting.ReverseLines(original),
		PostedBy: int64(actor), Reverses: journalID,
	})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE bank_deposit_matches SET reversed_on = $3, reversed_by = $4, reverse_reason = $5, reversal_journal_id = $6
		WHERE workspace_id = $1 AND id = $2`, ws, matchID, day.Format(time.DateOnly), actor, reason, posted.JournalID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// OpenSettlement is a settlement that still has cents to receive.
type OpenSettlement struct {
	ID             int64
	Provider       string
	Reference      string
	SettledOn      time.Time
	NetCents       int64
	MatchedCents   int64
	RemainingCents int64
}

// SettlementPosition explains the processor accounts on one date.
type SettlementPosition struct {
	AsOf time.Time
	// RecordedClearingCents is noncash tenders charged and not yet settled
	// (account 1141). Negative means refunds the processor has not netted yet.
	RecordedClearingCents int64
	// InTransitCents is settled money not yet matched to a bank deposit
	// (account 1140).
	InTransitCents int64
	// FeesCents is merchant fees expensed through the date (account 6230).
	FeesCents int64
	// SettledNetCents and MatchedCents come from the settlement and match
	// records, not the ledger.
	SettledNetCents int64
	MatchedCents    int64
	// UnexplainedCents is InTransitCents minus (SettledNetCents minus
	// MatchedCents). It is zero when the ledger and the records agree.
	UnexplainedCents int64
	Open             []OpenSettlement
}

// SettlementPositionAsOf reads the processor accounts and the settlement
// records on one date, in one consistent snapshot. A match counts from its
// deposit date until its reversal date, so a position at a period boundary
// shows the timing difference between settlement and deposit.
//
// Only the business's owner or an admin reads it (ErrSettlementRole), as
// for every settlement write.
func (s *SettlementStore) SettlementPositionAsOf(ctx context.Context, ws, actor int, asOf time.Time) (SettlementPosition, error) {
	if !validDay(asOf) {
		return SettlementPosition{}, ErrSettlementInput
	}
	day := calendarDate(asOf)
	tx, err := s.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return SettlementPosition{}, err
	}
	defer tx.Rollback(ctx)
	var manager bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members
		WHERE workspace_id = $1 AND user_id = $2 AND role IN ('owner', 'admin'))`, ws, actor).Scan(&manager); err != nil {
		return SettlementPosition{}, err
	}
	if !manager {
		return SettlementPosition{}, ErrSettlementRole
	}
	p := SettlementPosition{AsOf: day}
	balance := func(code string, out *int64) error {
		return tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
			FROM accounting_lines l
			JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
			JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
			WHERE l.workspace_id = $1 AND j.posted AND a.code = $2 AND j.entry_date <= $3`, ws, code, day.Format(time.DateOnly)).Scan(out)
	}
	for code, out := range map[string]*int64{"1141": &p.RecordedClearingCents, "1140": &p.InTransitCents, "6230": &p.FeesCents} {
		if err := balance(code, out); err != nil {
			return SettlementPosition{}, err
		}
	}
	if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(net_cents), 0)::bigint FROM processor_settlements WHERE workspace_id = $1 AND settled_on <= $2`,
		ws, day.Format(time.DateOnly)).Scan(&p.SettledNetCents); err != nil {
		return SettlementPosition{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(cents), 0)::bigint FROM bank_deposit_matches
		WHERE workspace_id = $1 AND deposited_on <= $2 AND (reversed_on IS NULL OR reversed_on > $2)`,
		ws, day.Format(time.DateOnly)).Scan(&p.MatchedCents); err != nil {
		return SettlementPosition{}, err
	}
	p.UnexplainedCents = p.InTransitCents - (p.SettledNetCents - p.MatchedCents)
	rows, err := tx.Query(ctx, `
		SELECT s.id, s.provider, s.reference, s.settled_on, s.net_cents,
		       COALESCE((SELECT SUM(m.cents) FROM bank_deposit_matches m
		                 WHERE m.workspace_id = s.workspace_id AND m.settlement_id = s.id
		                   AND m.deposited_on <= $2 AND (m.reversed_on IS NULL OR m.reversed_on > $2)), 0)::bigint
		FROM processor_settlements s WHERE s.workspace_id = $1 AND s.settled_on <= $2 ORDER BY s.settled_on, s.id`,
		ws, day.Format(time.DateOnly))
	if err != nil {
		return SettlementPosition{}, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (OpenSettlement, error) {
		var o OpenSettlement
		err := r.Scan(&o.ID, &o.Provider, &o.Reference, &o.SettledOn, &o.NetCents, &o.MatchedCents)
		o.RemainingCents = o.NetCents - o.MatchedCents
		return o, err
	})
	if err != nil {
		return SettlementPosition{}, err
	}
	for _, o := range all {
		if o.RemainingCents > 0 {
			p.Open = append(p.Open, o)
		}
	}
	return p, nil
}
