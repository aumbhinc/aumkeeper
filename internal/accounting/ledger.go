package accounting

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/export"
)

// Books 13 (#585): a trial balance as of a date and the ledger of one
// account for a period, so a balance can be followed from the trial
// balance to the journals behind it. Both read posted journals only, each
// line once, and only for an owner or admin of the business.

// Trial balance and ledger errors.
var (
	// ErrOutOfBalance means the posted journals do not sum to equal debits
	// and credits. The database refuses unbalanced journals, so this is a
	// fault to investigate, never a report to hand over.
	ErrOutOfBalance = errors.New("accounting: trial balance debits and credits differ")
	ErrBadPeriod    = errors.New("accounting: invalid period")
)

// TrialRow is one account of a trial balance. Its balance sits in the
// column of the side it falls on: Debit or Credit, never both. A contra
// account (accumulated depreciation, owner draws) therefore shows in the
// column opposite to the rest of its group.
type TrialRow struct {
	Account
	Debit, Credit int64 // cents
}

// TrialBalance lists every account with postings on or before AsOf.
type TrialBalance struct {
	AsOf                    time.Time
	Rows                    []TrialRow
	TotalDebit, TotalCredit int64
}

// Time zone contract. Journals are dated by calendar day, in the workspace's
// time zone. Every date this file takes (AsOf, From, To, and a paging
// cursor's Date) is reduced to the calendar day it shows in the location the
// caller gives it, and nothing here reads the workspace's zone. A caller
// holding an instant (time.Now(), a request time, a UTC timestamp) must first
// convert it with t.In(workspaceLocation). 2026-12-31 23:30 in Chicago is
// 2027-01-01 05:30 UTC: passed as UTC it asks for 1 January and takes in
// that day's postings, passed in Chicago it asks for 31 December.
//
// calendarDay keeps the calendar day of t as the caller sees it, which is how
// journals are dated: a sale at 11pm local time belongs to that local day.
func calendarDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// TrialBalanceAsOf returns the trial balance of posted journals dated on
// or before asOf, taken as a calendar day in the workspace's time zone (see
// calendarDay: convert an instant with In first). userID must be an owner or admin of the business, else
// ErrNotApprover. Archived accounts keep their rows. It returns
// ErrOutOfBalance and no report if the two columns differ.
func TrialBalanceAsOf(ctx context.Context, db DB, workspaceID, userID int64, asOf time.Time) (TrialBalance, error) {
	if asOf.IsZero() {
		return TrialBalance{}, ErrBadPeriod
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return TrialBalance{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return TrialBalance{}, err
	}
	// One statement, so every account is read at the same moment.
	accounts, _, err := Balances(ctx, tx, workspaceID, asOf)
	if err != nil {
		return TrialBalance{}, err
	}
	tb := TrialBalance{AsOf: calendarDay(asOf)}
	for _, b := range accounts {
		if b.Debit == 0 && b.Credit == 0 {
			continue
		}
		row := TrialRow{Account: b.Account}
		if net := b.Debit - b.Credit; net >= 0 {
			row.Debit = net
		} else {
			row.Credit = -net
		}
		tb.TotalDebit += row.Debit
		tb.TotalCredit += row.Credit
		tb.Rows = append(tb.Rows, row)
	}
	if tb.TotalDebit != tb.TotalCredit {
		return TrialBalance{}, fmt.Errorf("%w: debits %d, credits %d", ErrOutOfBalance, tb.TotalDebit, tb.TotalCredit)
	}
	return tb, tx.Commit(ctx)
}

// plain writes cents as a number a spreadsheet reads: 1500000 is
// "15000.00".
func plain(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// WriteCSV writes the trial balance: a header, one row per account and a
// last row of totals equal to TotalDebit and TotalCredit. An empty column
// means the balance is on the other side.
func (tb TrialBalance) WriteCSV(w io.Writer) error {
	cw := csv.NewWriter(w)
	amount := func(cents int64) string {
		if cents == 0 {
			return ""
		}
		return plain(cents)
	}
	rows := [][]string{{"Code", "Account", "Group", "Debit", "Credit"}}
	for _, r := range tb.Rows {
		rows = append(rows, []string{export.Cell(r.Code), export.Cell(r.Name), GroupNames[r.Group], amount(r.Debit), amount(r.Credit)})
	}
	rows = append(rows, []string{"", "Total as of " + tb.AsOf.Format(time.DateOnly), "", plain(tb.TotalDebit), plain(tb.TotalCredit)})
	if err := cw.WriteAll(rows); err != nil {
		return err
	}
	return cw.Error()
}

// LedgerFilter chooses what AccountLedger shows.
type LedgerFilter struct {
	AccountID int64
	// From and To are the first and last day of the period. A zero From
	// starts at the first journal, so the opening balance is zero.
	From, To time.Time
	// SourcePrefix lists only entries whose source key starts with it:
	// "pos-sale:" for counter sales, "pos-sale:42" for one of them.
	SourcePrefix string
	// PostedBy lists only entries posted by that user.
	PostedBy int64
	// Limit is the most entries one call returns: 0 means DefaultLedgerLimit,
	// above MaxLedgerLimit means MaxLedgerLimit, below 0 is ErrBadPeriod.
	Limit int
	// After continues a listing: pass the Next of the previous Ledger. The
	// zero value starts at the first entry.
	After LedgerCursor
}

// Paging of AccountLedger. The totals and balances of a Ledger always cover
// the whole period; only Entries is paged.
const (
	DefaultLedgerLimit = 500
	MaxLedgerLimit     = 2000
)

// LedgerCursor is the position after an entry, in listing order (date, then
// journal, then line). It is opaque to callers: copy it from Ledger.Next.
type LedgerCursor struct {
	Date              time.Time
	JournalID, LineID int64
}

// LedgerEntry is one posted line of the account.
type LedgerEntry struct {
	JournalID   int64
	LineID      int64
	Date        time.Time
	SourceKey   string
	Description string
	PostedBy    int64 // 0 for the system
	// Reverses is the journal this entry's journal reverses, or 0.
	// ReversedBy are the posted journals that reverse it, oldest first.
	Reverses      int64
	ReversedBy    []int64
	Debit, Credit int64
	// Balance is the account's balance after this line, on the account's
	// normal side, counting every line of the period whether listed or not.
	Balance int64
}

// Ledger is an account's period: Opening + movement = Closing, on the
// account's normal side. Opening, Debits, Credits and Closing always cover
// every posted line of the account; SourcePrefix and PostedBy only narrow
// Entries, so a filtered list never misstates the balance.
type Ledger struct {
	Account         Account
	From, To        time.Time
	Opening         int64
	Debits, Credits int64
	Closing         int64
	Entries         []LedgerEntry
	// More is true when the filter matches entries beyond those in Entries.
	// Call again with After set to Next to read them; an empty-looking page
	// with More false is the end of the list, never a cut-off.
	More bool
	Next LedgerCursor
}

// AccountLedger returns the ledger of one account of the business for a
// period; From and To are calendar days in the workspace's time zone (see
// calendarDay). userID must be an owner or admin of the business, else
// ErrNotApprover; an account of another business is ErrAccount.
//
// Entries come in pages of at most f.Limit, oldest first, and Ledger.More
// says whether another page follows. The balances do not depend on the
// page: Opening, Debits, Credits and Closing cover the whole period, and
// each entry's Balance is its running balance within it.
func AccountLedger(ctx context.Context, db DB, workspaceID, userID int64, f LedgerFilter) (Ledger, error) {
	if f.To.IsZero() || f.AccountID <= 0 || f.PostedBy < 0 || len(f.SourcePrefix) > maxSourceKey || f.Limit < 0 {
		return Ledger{}, ErrBadPeriod
	}
	limit := min(f.Limit, MaxLedgerLimit)
	if limit == 0 {
		limit = DefaultLedgerLimit
	}
	after := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	if f.After != (LedgerCursor{}) {
		if f.After.Date.IsZero() || f.After.JournalID <= 0 || f.After.LineID <= 0 {
			return Ledger{}, ErrBadPeriod
		}
		after = calendarDay(f.After.Date)
	}
	from, to := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), calendarDay(f.To)
	if !f.From.IsZero() {
		from = calendarDay(f.From)
	}
	if from.After(to) {
		return Ledger{}, ErrBadPeriod
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Ledger{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return Ledger{}, err
	}
	led := Ledger{From: from, To: to}
	a := &led.Account
	err = tx.QueryRow(ctx, `SELECT id, code, name, account_group, normal_side, COALESCE(parent_id, 0), active
		FROM accounting_accounts WHERE workspace_id = $1 AND id = $2`, workspaceID, f.AccountID).
		Scan(&a.ID, &a.Code, &a.Name, &a.Group, &a.NormalSide, &a.ParentID, &a.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ledger{}, fmt.Errorf("%w: account %d", ErrAccount, f.AccountID)
	}
	if err != nil {
		return Ledger{}, err
	}
	// One statement reads the opening balance, the period totals and the
	// entries at the same moment, so they always agree. The running balance
	// is taken before the list is narrowed.
	rows, err := tx.Query(ctx, `
		WITH mine AS (
			SELECT l.id AS line_id, l.debit_cents, l.credit_cents, j.id AS journal_id, j.entry_date, j.source_key,
			       j.description, COALESCE(j.posted_by, 0) AS posted_by, COALESCE(j.reverses_journal_id, 0) AS reverses
			FROM accounting_lines l
			JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
			WHERE l.workspace_id = $1 AND l.account_id = $2 AND j.posted AND j.entry_date <= $4::date
		), opening AS (
			SELECT COALESCE(SUM(debit_cents), 0)::bigint AS debit, COALESCE(SUM(credit_cents), 0)::bigint AS credit
			FROM mine WHERE entry_date < $3::date
		), period AS (
			SELECT m.*, (SUM(m.debit_cents - m.credit_cents) OVER (ORDER BY m.entry_date, m.journal_id, m.line_id))::bigint AS net_after
			FROM mine m WHERE m.entry_date >= $3::date
		), totals AS (
			SELECT COALESCE(SUM(debit_cents), 0)::bigint AS debit, COALESCE(SUM(credit_cents), 0)::bigint AS credit FROM period
		)
		SELECT o.debit, o.credit, t.debit, t.credit,
		       p.journal_id, p.line_id, p.entry_date, p.source_key, p.description, p.posted_by, p.reverses,
		       p.debit_cents, p.credit_cents, p.net_after,
		       ARRAY(SELECT r.id FROM accounting_journals r
		             WHERE r.workspace_id = $1 AND r.reverses_journal_id = p.journal_id AND r.posted ORDER BY r.id)::bigint[]
		FROM opening o
		CROSS JOIN totals t
		LEFT JOIN period p ON ($5::text = '' OR starts_with(p.source_key, $5::text)) AND ($6::bigint = 0 OR p.posted_by = $6::bigint)
		       AND ($9::bigint = 0 OR (p.entry_date, p.journal_id, p.line_id) > ($7::date, $8::bigint, $9::bigint))
		ORDER BY p.entry_date, p.journal_id, p.line_id
		LIMIT $10`,
		workspaceID, f.AccountID, from, to, f.SourcePrefix, f.PostedBy, after, f.After.JournalID, f.After.LineID, limit+1)
	if err != nil {
		return Ledger{}, err
	}
	defer rows.Close()
	sign := int64(1)
	if a.NormalSide == "credit" {
		sign = -1
	}
	var openDebit, openCredit int64
	seen := false
	for rows.Next() {
		var (
			journalID, lineID, postedBy, reverses, debit, credit, netAfter *int64
			date                                                           *time.Time
			source, description                                            *string
			reversedBy                                                     []int64
		)
		if err := rows.Scan(&openDebit, &openCredit, &led.Debits, &led.Credits,
			&journalID, &lineID, &date, &source, &description, &postedBy, &reverses, &debit, &credit, &netAfter, &reversedBy); err != nil {
			return Ledger{}, err
		}
		seen = true
		if journalID == nil { // no entry matched; the row carries the balances only
			continue
		}
		if len(led.Entries) == limit { // the one row past the page: there is more
			led.More = true
			continue
		}
		led.Entries = append(led.Entries, LedgerEntry{
			JournalID: *journalID, LineID: *lineID, Date: *date, SourceKey: *source, Description: *description, PostedBy: *postedBy,
			Reverses: *reverses, ReversedBy: reversedBy, Debit: *debit, Credit: *credit,
			Balance: sign * (openDebit - openCredit + *netAfter),
		})
	}
	if err := rows.Err(); err != nil {
		return Ledger{}, err
	}
	rows.Close()
	if !seen {
		return Ledger{}, errors.New("accounting: ledger query returned no balance row")
	}
	if n := len(led.Entries); led.More && n > 0 {
		last := led.Entries[n-1]
		led.Next = LedgerCursor{Date: last.Date, JournalID: last.JournalID, LineID: last.LineID}
	}
	led.Opening = sign * (openDebit - openCredit)
	led.Closing = led.Opening + sign*(led.Debits-led.Credits)
	return led, tx.Commit(ctx)
}

// Describe is a one-line statement of the period for a person or a log:
// "1110 Checking: opening 100.00 + debits 5.00 - credits 2.00 = closing 103.00".
func (l Ledger) Describe() string {
	plus, minus := "debits", "credits"
	in, out := l.Debits, l.Credits
	if l.Account.NormalSide == "credit" {
		plus, minus, in, out = minus, plus, out, in
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s: opening %s + %s %s - %s %s = closing %s",
		l.Account.Code, l.Account.Name, plain(l.Opening), plus, plain(in), minus, plain(out), plain(l.Closing)))
}
