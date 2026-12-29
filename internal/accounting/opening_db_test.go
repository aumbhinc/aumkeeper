package accounting_test

// Books 02 (#579) against a real database: opening balances are drafted,
// previewed, approved by the owner and posted once; setup resumes without
// duplicates; incomplete mappings, unexplained differences and stale
// approvals are refused; cancelling posts nothing.

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/repository"
)

var openingDay = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func TestOpeningBalancesPostOnce(t *testing.T) {
	pool := booksPool(t, "books_opening")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)

	// The owner renames checking, then setup is interrupted and resumed:
	// seeding again adds nothing and keeps the name.
	if err := accounting.RenameAccount(ctx, pool, a.ws, owner, a.id("1110"), "Main Street Bank checking"); err != nil {
		t.Fatal(err)
	}
	if err := accounting.SeedCatalog(ctx, pool, a.ws); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_accounts WHERE workspace_id = $1`, a.ws); n != 114 {
		t.Errorf("%d accounts after seeding twice, want 114", n)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_accounts WHERE id = $1 AND name = 'Main Street Bank checking'`, a.id("1110")); n != 1 {
		t.Error("seeding again overwrote a renamed account")
	}

	// $45,000 in the bank, funded by $30,000 owner capital and a $15,000 loan.
	opening := accounting.Opening{Date: openingDay,
		Assets:        []accounting.OpeningBalance{{AccountID: a.id("1110"), Cents: 4500000}},
		Liabilities:   []accounting.OpeningBalance{{AccountID: a.id("2220"), Cents: 1500000}},
		Contributions: []accounting.OpeningBalance{{AccountID: a.id("3100"), Cents: 3000000}},
	}
	d, err := accounting.SaveOpening(ctx, pool, a.ws, owner, opening, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Saved again on resume: a new version, still nothing in the books.
	d, err = accounting.SaveOpening(ctx, pool, a.ws, owner, opening, d.Version)
	if err != nil || d.Version != 2 || d.Difference != 0 || d.Status != "draft" || len(d.Lines) != 3 {
		t.Fatalf("draft %+v, %v", d, err)
	}
	var debit, credit int64
	for _, l := range d.Lines {
		debit += l.DebitCents
		credit += l.CreditCents
	}
	if debit != 4500000 || credit != 4500000 {
		t.Errorf("preview sides %d / %d, want 4500000", debit, credit)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 0 {
		t.Fatalf("%d journals before approval", n)
	}
	// An approval of the version before is stale.
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, 1); !errors.Is(err, accounting.ErrOpeningChanged) {
		t.Errorf("stale approval: %v", err)
	}
	posted, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, 2)
	if err != nil || posted.Status != "posted" || posted.JournalID == 0 {
		t.Fatalf("approve: %+v, %v", posted, err)
	}
	again, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, 2)
	if err != nil || again.JournalID != posted.JournalID {
		t.Errorf("approving again: %+v, %v", again, err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 1 {
		t.Errorf("%d journals after approving twice", n)
	}
	_, groups, err := accounting.Balances(ctx, pool, a.ws, openingDay)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		want := map[int]int64{1: 4500000, 2: 1500000, 3: 3000000}[g.Group]
		if g.Total != want {
			t.Errorf("group %d total %d, want %d", g.Group, g.Total, want)
		}
	}
	// Once posted, the draft can't be edited or cancelled.
	if _, err := accounting.SaveOpening(ctx, pool, a.ws, owner, opening, 2); !errors.Is(err, accounting.ErrOpeningClosed) {
		t.Errorf("edited posted opening balances: %v", err)
	}
	if err := accounting.CancelOpening(ctx, pool, a.ws, owner, 2); !errors.Is(err, accounting.ErrOpeningClosed) {
		t.Errorf("cancelled posted opening balances: %v", err)
	}
}

func TestOpeningBalancesBlocked(t *testing.T) {
	pool := booksPool(t, "books_opening_blocked")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	bal := func(id, cents int64) []accounting.OpeningBalance {
		return []accounting.OpeningBalance{{AccountID: id, Cents: cents}}
	}

	// Incomplete or wrong mappings are refused at save.
	bad := map[string]accounting.Opening{
		"loan as owner money":   {Date: openingDay, Assets: bal(a.id("1110"), 100), Contributions: bal(a.id("2220"), 100)},
		"owner money as a loan": {Date: openingDay, Assets: bal(a.id("1110"), 100), Liabilities: bal(a.id("3100"), 100)},
		"draws as capital":      {Date: openingDay, Assets: bal(a.id("1110"), 100), Contributions: bal(a.id("3160"), 100)},
		"expense as an asset":   {Date: openingDay, Assets: bal(a.id("6150"), 100), Contributions: bal(a.id("3100"), 100)},
		"no account":            {Date: openingDay, Assets: bal(0, 100), Contributions: bal(a.id("3100"), 100)},
		"zero amount":           {Date: openingDay, Assets: bal(a.id("1110"), 0), Contributions: bal(a.id("3100"), 100)},
		"another shop":          {Date: openingDay, Assets: bal(b.id("1110"), 100), Contributions: bal(a.id("3100"), 100)},
	}
	for name, o := range bad {
		if _, err := accounting.SaveOpening(ctx, pool, a.ws, owner, o, 0); !errors.Is(err, accounting.ErrOpeningMapping) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := accounting.SaveOpening(ctx, pool, a.ws, owner, accounting.Opening{Assets: bal(a.id("1110"), 100)}, 0); err == nil {
		t.Error("saved without an opening date")
	}

	// An unexplained $15,000 is shown in the preview and blocks approval.
	d, err := accounting.SaveOpening(ctx, pool, a.ws, owner, accounting.Opening{Date: openingDay,
		Assets: bal(a.id("1110"), 4500000), Contributions: bal(a.id("3100"), 3000000)}, 0)
	if err != nil || d.Difference != 1500000 {
		t.Fatalf("draft with a difference: %+v, %v", d, err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version); !errors.Is(err, accounting.ErrOpeningDifference) {
		t.Errorf("approved an unexplained difference: %v", err)
	}
	// An account archived after saving blocks approval too.
	d, err = accounting.SaveOpening(ctx, pool, a.ws, owner, accounting.Opening{Date: openingDay,
		Assets: bal(a.id("1120"), 100), Contributions: bal(a.id("3100"), 100)}, d.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.ArchiveAccount(ctx, pool, a.ws, owner, a.id("1120")); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version); !errors.Is(err, accounting.ErrOpeningMapping) {
		t.Errorf("approved onto an archived account: %v", err)
	}

	// Cancelling posts nothing; a cancelled draft can't be approved, and
	// setup can start again from it.
	if err := accounting.CancelOpening(ctx, pool, a.ws, owner, d.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version); !errors.Is(err, accounting.ErrOpeningClosed) {
		t.Errorf("approved a cancelled draft: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 0 {
		t.Errorf("%d journals after refusals and a cancel", n)
	}
	if d2, err := accounting.SaveOpening(ctx, pool, a.ws, owner, accounting.Opening{Date: openingDay,
		Assets: bal(a.id("1110"), 100), Contributions: bal(a.id("3100"), 100)}, d.Version); err != nil || d2.Status != "draft" {
		t.Errorf("restart after cancel: %+v, %v", d2, err)
	}
}

func TestOpeningBalancesRoles(t *testing.T) {
	pool := booksPool(t, "books_opening_roles")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	users := repository.NewAccountRepository(repository.New(pool))
	clerk, err := users.UpsertUser(ctx, "clerk@opening.example")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := users.UpsertUser(ctx, "admin@opening.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member'), ($1, $3, 'admin')`,
		a.ws, clerk.ID, admin.ID); err != nil {
		t.Fatal(err)
	}
	o := accounting.Opening{Date: openingDay,
		Assets:        []accounting.OpeningBalance{{AccountID: a.id("1110"), Cents: 1000}},
		Contributions: []accounting.OpeningBalance{{AccountID: a.id("3100"), Cents: 1000}}}
	if _, err := accounting.SaveOpening(ctx, pool, a.ws, int64(clerk.ID), o, 0); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("member saved: %v", err)
	}
	if _, err := accounting.PreviewOpening(ctx, pool, a.ws, int64(clerk.ID)); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("member previewed: %v", err)
	}
	d, err := accounting.SaveOpening(ctx, pool, a.ws, int64(admin.ID), o, 0)
	if err != nil {
		t.Fatalf("admin prepares: %v", err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, int64(admin.ID), d.Version); !errors.Is(err, accounting.ErrNotOwner) {
		t.Errorf("admin approved: %v", err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, int64(b.owner.ID), d.Version); !errors.Is(err, accounting.ErrNotOwner) {
		t.Errorf("another shop's owner approved: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 0 {
		t.Errorf("%d journals after denied approvals", n)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, int64(a.owner.ID), d.Version); err != nil {
		t.Errorf("owner approves: %v", err)
	}
}

// Books 16 (#586): opening stock, receivables and payables must be backed
// by line-level detail that adds up, and nothing already in the ledger on
// or before the opening date may be counted again. The preview reports
// every exception, approval is refused while any remain, and once they
// are resolved the trial balance on the opening date is exactly the
// balances entered.
func TestOpeningBalancesTieOut(t *testing.T) {
	pool := booksPool(t, "books_opening_tieout")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	detail := func(pairs ...any) []accounting.OpeningDetail {
		var out []accounting.OpeningDetail
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, accounting.OpeningDetail{Ref: pairs[i].(string), Cents: int64(pairs[i+1].(int))})
		}
		return out
	}
	// $1,000 checking, $500 stock, $300 owed by customers, $200 owed to
	// a vendor, $1,600 owner capital. Stock has no detail and the vendor
	// detail is $50 short.
	opening := func(stock, payables []accounting.OpeningDetail) accounting.Opening {
		return accounting.Opening{Date: openingDay,
			Assets: []accounting.OpeningBalance{
				{AccountID: a.id("1110"), Cents: 100000},
				{AccountID: a.id(accounting.CodeInventory), Cents: 50000, Detail: stock},
				{AccountID: a.id("1150"), Cents: 30000, Detail: detail("Rosa Diaz", 20000, "Lee Catering", 10000)},
			},
			Liabilities:   []accounting.OpeningBalance{{AccountID: a.id(accounting.CodeAccountsPayable), Cents: 20000, Detail: payables}},
			Contributions: []accounting.OpeningBalance{{AccountID: a.id("3100"), Cents: 160000}},
		}
	}
	d, err := accounting.SaveOpening(ctx, pool, a.ws, owner, opening(nil, detail("Valley Wholesale", 15000)), 0)
	if err != nil || d.Difference != 0 {
		t.Fatalf("draft: %+v, %v", d, err)
	}
	want := []accounting.OpeningException{
		{AccountID: a.id(accounting.CodeInventory), Code: accounting.CodeInventory, Kind: accounting.ExceptionNoDetail, BalanceCents: 50000, DifferenceCents: 50000},
		{AccountID: a.id(accounting.CodeAccountsPayable), Code: accounting.CodeAccountsPayable, Kind: accounting.ExceptionDetailDifference, BalanceCents: 20000, DetailCents: 15000, DifferenceCents: 5000},
	}
	sameExceptions := func(label string, got, want []accounting.OpeningException) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: exceptions %+v, want %+v", label, got, want)
		}
		for i := range want {
			g := got[i]
			g.Name = ""
			if g != want[i] {
				t.Errorf("%s: exception %d is %+v, want %+v", label, i, got[i], want[i])
			}
		}
	}
	sameExceptions("save", d.Exceptions, want)
	p, err := accounting.PreviewOpening(ctx, pool, a.ws, owner)
	if err != nil {
		t.Fatal(err)
	}
	sameExceptions("preview", p.Exceptions, want)
	_, err = accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version)
	var unreconciled *accounting.OpeningUnreconciledError
	if !errors.Is(err, accounting.ErrOpeningUnreconciled) || !errors.As(err, &unreconciled) {
		t.Fatalf("approved without detail: %v", err)
	}
	sameExceptions("approve", unreconciled.Exceptions, want)

	// Detail lines need a plain name, an amount and no repeats.
	for name, bad := range map[string][]accounting.OpeningDetail{
		"no name":      detail("", 50000),
		"padded name":  detail(" Flour", 50000),
		"zero amount":  detail("Flour", 50000, "Sugar", 0),
		"negative":     detail("Flour", 60000, "Sugar", -10000),
		"listed twice": detail("Flour", 25000, "Flour", 25000),
	} {
		if _, err := accounting.SaveOpening(ctx, pool, a.ws, owner, opening(bad, detail("Valley Wholesale", 20000)), d.Version); !errors.Is(err, accounting.ErrOpeningDetail) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// With the detail complete, the draft is clean. Another business's
	// earlier postings are not this one's concern.
	if _, err := accounting.PostEntry(ctx, pool, accounting.Journal{WorkspaceID: b.ws, Date: openingDay.AddDate(0, 0, -3),
		SourceKey: "history:b", Description: "B history", PostedBy: int64(b.owner.ID),
		Lines: []accounting.Line{{AccountID: b.id("1100"), DebitCents: 999}, {AccountID: b.id("3190"), CreditCents: 999}}}); err != nil {
		t.Fatal(err)
	}
	d, err = accounting.SaveOpening(ctx, pool, a.ws, owner,
		opening(detail("Flour", 30000, "Sugar", 20000), detail("Valley Wholesale", 15000, "Mill Co", 5000)), d.Version)
	if err != nil || len(d.Exceptions) != 0 {
		t.Fatalf("complete draft: %+v, %v", d.Exceptions, err)
	}

	// Cash history already booked the day before opening (a #831
	// adjustment, say) would be counted twice; a sale after the opening
	// date is not history.
	history, err := accounting.PostEntry(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: openingDay.AddDate(0, 0, -1),
		SourceKey: "history:cash", Description: "Cash before opening", PostedBy: owner,
		Lines: []accounting.Line{{AccountID: a.id("1100"), DebitCents: 2500}, {AccountID: a.id("3190"), CreditCents: 2500}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.PostEntry(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: openingDay.AddDate(0, 0, 1),
		SourceKey: "later:sale", Description: "Sale after opening", PostedBy: owner,
		Lines: []accounting.Line{{AccountID: a.id("1100"), DebitCents: 700}, {AccountID: a.id("4100"), CreditCents: 700}}}); err != nil {
		t.Fatal(err)
	}
	posted := []accounting.OpeningException{
		{AccountID: a.id("1100"), Code: "1100", Kind: accounting.ExceptionPostedBefore, PostedCents: 2500, DifferenceCents: 2500},
		{AccountID: a.id("3190"), Code: "3190", Kind: accounting.ExceptionPostedBefore, PostedCents: 2500, DifferenceCents: 2500},
	}
	if p, err = accounting.PreviewOpening(ctx, pool, a.ws, owner); err != nil {
		t.Fatal(err)
	}
	sameExceptions("history preview", p.Exceptions, posted)
	if _, err = accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version); !errors.As(err, &unreconciled) {
		t.Fatalf("approved over earlier postings: %v", err)
	}
	sameExceptions("history approve", unreconciled.Exceptions, posted)
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = 'opening-balances'`, a.ws); n != 0 {
		t.Fatalf("%d opening journals after refusals", n)
	}

	// Reversing the history on the same day clears it; the opening then
	// posts once and the trial balance on the opening date is exactly
	// what the owner entered.
	if _, err := accounting.PostEntry(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: openingDay.AddDate(0, 0, -1),
		SourceKey: "history:cash-reversal", Description: "Undo cash before opening", PostedBy: owner, Reverses: history.JournalID,
		Lines: []accounting.Line{{AccountID: a.id("3190"), DebitCents: 2500}, {AccountID: a.id("1100"), CreditCents: 2500}}}); err != nil {
		t.Fatal(err)
	}
	done, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version)
	if err != nil || done.Status != "posted" {
		t.Fatalf("approve after resolving: %+v, %v", done, err)
	}
	if again, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version); err != nil || again.JournalID != done.JournalID {
		t.Errorf("approving again: %+v, %v", again, err)
	}
	tb, err := accounting.TrialBalanceAsOf(ctx, pool, a.ws, owner, openingDay)
	if err != nil {
		t.Fatal(err)
	}
	entered := map[string][2]int64{"1110": {100000, 0}, accounting.CodeInventory: {50000, 0}, "1150": {30000, 0},
		accounting.CodeAccountsPayable: {0, 20000}, "3100": {0, 160000}}
	got := map[string][2]int64{}
	for _, r := range tb.Rows {
		if r.Debit != 0 || r.Credit != 0 {
			got[r.Code] = [2]int64{r.Debit, r.Credit}
		}
	}
	if len(got) != len(entered) {
		t.Errorf("trial balance on the opening date %v, want %v", got, entered)
	}
	for code, w := range entered {
		if got[code] != w {
			t.Errorf("trial balance %s: %v, want %v", code, got[code], w)
		}
	}

	// Another business's owner sees nothing of this one.
	if _, err := accounting.PreviewOpening(ctx, pool, a.ws, int64(b.owner.ID)); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("another shop's owner previewed: %v", err)
	}
}

// Opening balances dated inside a closed period are refused (#587) and
// nothing posts.
func TestOpeningBalancesClosedPeriod(t *testing.T) {
	pool := booksPool(t, "books_opening_closed")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	d, err := accounting.SaveOpening(ctx, pool, a.ws, owner, accounting.Opening{Date: openingDay,
		Assets:        []accounting.OpeningBalance{{AccountID: a.id("1110"), Cents: 1000}},
		Contributions: []accounting.OpeningBalance{{AccountID: a.id("3100"), Cents: 1000}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.CloseBooks(ctx, pool, a.ws, owner, openingDay); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version); !errors.Is(err, accounting.ErrPeriodClosed) {
		t.Errorf("approved into a closed period: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 0 {
		t.Errorf("%d journals after a closed-period refusal", n)
	}
	if p, err := accounting.PreviewOpening(ctx, pool, a.ws, owner); err != nil || p.Status != "draft" {
		t.Errorf("draft after refusal: %+v, %v", p, err)
	}
}
