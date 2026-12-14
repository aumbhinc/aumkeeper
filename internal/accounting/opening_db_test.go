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
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_accounts WHERE workspace_id = $1`, a.ws); n != 113 {
		t.Errorf("%d accounts after seeding twice, want 113", n)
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
