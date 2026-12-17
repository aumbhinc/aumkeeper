package accounting

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"time"

	"aumkeeper/internal/export"
)

// Books 14 (#455): a cash flow statement for a period, by the direct
// method, from the cash movements the ledger recorded. Every posted journal
// that changes the business's cash is split by its other lines: each
// non-cash line's credit minus debit is the cash it brought in (positive)
// or paid out (negative). A balanced journal's non-cash lines always sum
// to its cash movement, so the statement's net change equals the change in
// the cash accounts over the period, line for line, with nothing estimated.

// ManagementReportNote labels every financial statement AumKeeper produces.
const ManagementReportNote = "Management report from the AumKeeper ledger. Not audited, not a tax filing. " +
	"Built from recorded entries; it does not claim full GAAP or IFRS presentation."

// CashActivity is the part of a cash flow statement a movement belongs to.
type CashActivity int

// Cash flow activities, in statement order.
const (
	CashOperating CashActivity = iota + 1
	CashInvesting
	CashFinancing
	// CashOpeningBalances is cash recorded against opening balance equity
	// (3190) while the books were set up: neither earned nor borrowed, so
	// it is shown on its own rather than mixed into the three activities.
	CashOpeningBalances
)

// CashActivityNames name each activity on the statement.
var CashActivityNames = map[CashActivity]string{
	CashOperating:       "Operating activities",
	CashInvesting:       "Investing activities",
	CashFinancing:       "Financing activities",
	CashOpeningBalances: "Opening balances recorded",
}

// CashAccountCodes are the starter codes whose accounts, and every
// subaccount under them, hold cash: cash on hand, checking, savings, petty
// cash and the cash drawer transfers clearing account (cash moving between
// a drawer and the bank). Moving money between two of them is a transfer
// and never appears on the statement. Processor and noncash tender
// clearing (1140, 1141) are not cash: card money counts once it settles
// into one of these accounts.
var CashAccountCodes = []string{"1100", "1110", "1120", "1130", "1131"}

// codeNumber is the number the first four characters of an account code
// spell, or -1 if they are not four digits. Subaccount codes such as
// "1230.1" keep their parent's range.
func codeNumber(code string) int {
	if len(code) < 4 {
		return -1
	}
	n := 0
	for _, c := range code[:4] {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// CashActivityOf classifies the other side of a cash movement by its
// account. Equity is financing (capital in, owner draws and distributions
// out), except opening balance equity. Loans, mortgages and leases (2210 to
// 2249) are financing. Long-lived assets, investments and deposits (1210
// to 1329) are investing. Everything else (revenue, cost of goods,
// expenses, other income and expenses including interest, receivables,
// inventory, payables, tax and wages owed) is operating.
func CashActivityOf(a Account) CashActivity {
	n := codeNumber(a.Code)
	switch a.Group {
	case GroupEquity:
		if n == 3190 {
			return CashOpeningBalances
		}
		return CashFinancing
	case GroupLiabilities:
		if n >= 2210 && n <= 2249 {
			return CashFinancing
		}
	case GroupAssets:
		if n >= 1210 && n <= 1329 {
			return CashInvesting
		}
	}
	return CashOperating
}

// CashFlowRow is the cash one account accounted for over the period:
// positive came in, negative went out. Journals counts the cash journals
// with a line on the account, for drilling down through AccountLedger.
type CashFlowRow struct {
	Account
	Cents    int64
	Journals int64
}

// CashFlowSection is one activity's rows, ordered by account code.
type CashFlowSection struct {
	Activity CashActivity
	Name     string
	Rows     []CashFlowRow
	Net      int64
}

// CashFlow is the statement: Opening + Net = Closing, where Opening and
// Closing are the cash accounts' balances before From and at the end of To.
type CashFlow struct {
	From, To         time.Time
	Opening, Closing int64
	// Sections always holds operating, investing and financing, in that
	// order, then opening balances when any were recorded in the period.
	Sections []CashFlowSection
	Net      int64
	// Transfers counts the period's journals that moved money only between
	// cash accounts and so are left out.
	Transfers int64
}

// ErrCashFlowMismatch means the statement's net change differs from the
// change in the cash accounts. Posted journals are balanced, so this is a
// fault to investigate, never a report to hand over.
var ErrCashFlowMismatch = errors.New("accounting: cash flow does not reconcile to the cash accounts")

// CashFlowFor returns the cash flow statement of the business for the
// period from through to, both calendar days in the workspace's time zone
// (see calendarDay: convert an instant with In first). A zero from starts
// at the first journal. userID must be an owner or admin of the business,
// else ErrNotApprover. Only posted journals count.
func CashFlowFor(ctx context.Context, db DB, workspaceID, userID int64, from, to time.Time) (CashFlow, error) {
	if to.IsZero() {
		return CashFlow{}, ErrBadPeriod
	}
	start, end := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), calendarDay(to)
	if !from.IsZero() {
		start = calendarDay(from)
	}
	if start.After(end) {
		return CashFlow{}, ErrBadPeriod
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return CashFlow{}, err
	}
	defer tx.Rollback(ctx)
	if err := approver(ctx, tx, workspaceID, userID); err != nil {
		return CashFlow{}, err
	}
	// One statement reads the cash balances and the movements at the same
	// moment, so they always reconcile.
	rows, err := tx.Query(ctx, `
		WITH RECURSIVE cash AS (
			SELECT id FROM accounting_accounts
			WHERE workspace_id = $1 AND account_group = 1 AND code = ANY($2::text[])
			UNION
			SELECT a.id FROM accounting_accounts a JOIN cash c ON a.parent_id = c.id
			WHERE a.workspace_id = $1
		), cash_lines AS (
			SELECT l.journal_id, j.entry_date, l.debit_cents - l.credit_cents AS net
			FROM accounting_lines l
			JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
			WHERE l.workspace_id = $1 AND j.posted AND j.entry_date <= $4::date AND l.account_id IN (SELECT id FROM cash)
		), period AS (
			SELECT journal_id, SUM(net) AS net FROM cash_lines WHERE entry_date >= $3::date GROUP BY journal_id
		), ends AS (
			SELECT COALESCE(SUM(net) FILTER (WHERE entry_date < $3::date), 0)::bigint AS opening,
			       COALESCE(SUM(net), 0)::bigint AS closing,
			       (SELECT COUNT(*) FROM period p WHERE p.net = 0)::bigint AS transfers
			FROM cash_lines
		), flows AS (
			SELECT l.account_id, SUM(l.credit_cents - l.debit_cents)::bigint AS cents, COUNT(DISTINCT l.journal_id)::bigint AS journals
			FROM accounting_lines l
			JOIN period p ON p.journal_id = l.journal_id AND p.net <> 0
			WHERE l.workspace_id = $1 AND l.account_id NOT IN (SELECT id FROM cash)
			GROUP BY l.account_id
		)
		SELECT e.opening, e.closing, e.transfers,
		       a.id, a.code, a.name, a.account_group, a.normal_side, COALESCE(a.parent_id, 0), a.active, f.cents, f.journals
		FROM ends e
		LEFT JOIN (flows f JOIN accounting_accounts a ON a.workspace_id = $1 AND a.id = f.account_id) ON true
		ORDER BY a.code`, workspaceID, CashAccountCodes, start, end)
	if err != nil {
		return CashFlow{}, err
	}
	defer rows.Close()
	cf := CashFlow{From: start, To: end}
	if from.IsZero() {
		cf.From = time.Time{}
	}
	sections := map[CashActivity]*CashFlowSection{}
	for _, act := range []CashActivity{CashOperating, CashInvesting, CashFinancing, CashOpeningBalances} {
		sections[act] = &CashFlowSection{Activity: act, Name: CashActivityNames[act]}
	}
	seen := false
	for rows.Next() {
		var (
			id, parentID, cents, journals *int64
			code, name, side              *string
			group                         *int
			active                        *bool
		)
		if err := rows.Scan(&cf.Opening, &cf.Closing, &cf.Transfers,
			&id, &code, &name, &group, &side, &parentID, &active, &cents, &journals); err != nil {
			return CashFlow{}, err
		}
		seen = true
		if id == nil { // no movement: the row carries the balances only
			continue
		}
		r := CashFlowRow{
			Account: Account{ID: *id, Code: *code, Name: *name, Group: *group, NormalSide: *side, ParentID: *parentID, Active: *active},
			Cents:   *cents, Journals: *journals,
		}
		if r.Cents == 0 {
			continue // in and out within the period, for example a sale's stock and its cost
		}
		s := sections[CashActivityOf(r.Account)]
		s.Rows = append(s.Rows, r)
		s.Net += r.Cents
		cf.Net += r.Cents
	}
	if err := rows.Err(); err != nil {
		return CashFlow{}, err
	}
	rows.Close()
	if !seen {
		return CashFlow{}, errors.New("accounting: cash flow query returned no balance row")
	}
	for _, act := range []CashActivity{CashOperating, CashInvesting, CashFinancing} {
		cf.Sections = append(cf.Sections, *sections[act])
	}
	if s := sections[CashOpeningBalances]; len(s.Rows) > 0 {
		cf.Sections = append(cf.Sections, *s)
	}
	if cf.Opening+cf.Net != cf.Closing {
		return CashFlow{}, fmt.Errorf("%w: opening %d + net %d, closing %d", ErrCashFlowMismatch, cf.Opening, cf.Net, cf.Closing)
	}
	return cf, tx.Commit(ctx)
}

// Section returns the statement's section for an activity, empty if it has
// none.
func (cf CashFlow) Section(act CashActivity) CashFlowSection {
	for _, s := range cf.Sections {
		if s.Activity == act {
			return s
		}
	}
	return CashFlowSection{Activity: act, Name: CashActivityNames[act]}
}

// WriteCSV writes the statement with four columns on every row: a title
// row, the management report note, a header, each section's accounts and
// its net, then the net change, cash at the start and cash at the end.
// Amounts are positive for cash in and negative for cash out.
func (cf CashFlow) WriteCSV(w io.Writer) error {
	cw := csv.NewWriter(w)
	period := "to " + cf.To.Format(time.DateOnly)
	if !cf.From.IsZero() {
		period = cf.From.Format(time.DateOnly) + " to " + cf.To.Format(time.DateOnly)
	}
	rows := [][]string{
		{"Cash flow statement (direct method)", "", period, ""},
		{ManagementReportNote, "", "", ""},
		{"Activity", "Code", "Account", "Amount"},
	}
	for _, s := range cf.Sections {
		for _, r := range s.Rows {
			rows = append(rows, []string{s.Name, export.Cell(r.Code), export.Cell(r.Name), plain(r.Cents)})
		}
		rows = append(rows, []string{s.Name, "", "Net cash from " + s.Name, plain(s.Net)})
	}
	rows = append(rows,
		[]string{"", "", "Net change in cash", plain(cf.Net)},
		[]string{"", "", "Cash at start", plain(cf.Opening)},
		[]string{"", "", "Cash at end", plain(cf.Closing)},
	)
	if err := cw.WriteAll(rows); err != nil {
		return err
	}
	return cw.Error()
}
