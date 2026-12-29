package accounting_test

// Books 01 (#574) against a real database: the eight groups and their
// starter counts, contra balances, custom subaccounts without cycles,
// archival that keeps history, and group totals that reconcile to their
// lines without counting rollups twice.

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/repository"
)

func TestChartGroupsAndContraBalances(t *testing.T) {
	pool := booksPool(t, "books_chart")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// Starter counts per group: 25, 16, 11, 11, 12, 28, 5 and 6.
	_, groups, err := accounting.Balances(ctx, pool, a.ws, day)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]int{1: 25, 2: 16, 3: 11, 4: 11, 5: 12, 6: 28, 7: 5, 8: 6}
	if len(groups) != 8 {
		t.Fatalf("%d groups", len(groups))
	}
	for _, g := range groups {
		if g.Accounts != want[g.Group] || g.Total != 0 || g.Name == "" {
			t.Errorf("group %d %s: %d accounts, total %d", g.Group, g.Name, g.Accounts, g.Total)
		}
	}

	post := func(key string, lines ...accounting.Line) {
		t.Helper()
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: key, Lines: lines}); err != nil {
			t.Fatal(err)
		}
	}
	// $30,000 owner capital into checking; $500 drawn; $10,000 equipment
	// bought; $2,000 depreciation.
	post("capital", accounting.Line{AccountID: a.id("1110"), DebitCents: 3000000}, accounting.Line{AccountID: a.id("3100"), CreditCents: 3000000})
	post("draw", accounting.Line{AccountID: a.id("3160"), DebitCents: 50000}, accounting.Line{AccountID: a.id("1110"), CreditCents: 50000})
	post("equipment", accounting.Line{AccountID: a.id("1230"), DebitCents: 1000000}, accounting.Line{AccountID: a.id("1110"), CreditCents: 1000000})
	post("depreciation", accounting.Line{AccountID: a.id("6350"), DebitCents: 200000}, accounting.Line{AccountID: a.id("1280"), CreditCents: 200000})

	accounts, groups, err := accounting.Balances(ctx, pool, a.ws, day)
	if err != nil {
		t.Fatal(err)
	}
	own := map[string]int64{}
	for _, b := range accounts {
		own[b.Code] = b.Own
	}
	// Contra accounts show positive on their own side and reduce the group.
	if own["3160"] != 50000 || own["1280"] != 200000 || own["3100"] != 3000000 || own["1110"] != 1950000 {
		t.Errorf("balances: draws %d, accumulated depreciation %d, capital %d, checking %d", own["3160"], own["1280"], own["3100"], own["1110"])
	}
	total := map[int]int64{}
	for _, g := range groups {
		total[g.Group] = g.Total
	}
	// Assets: 19,500 checking + 10,000 equipment - 2,000 depreciation.
	if total[1] != 2750000 || total[3] != 2950000 || total[6] != 200000 {
		t.Errorf("group totals: assets %d, equity %d, expenses %d", total[1], total[3], total[6])
	}
	// Assets = liabilities + equity + (revenue - expenses).
	if total[1] != total[2]+total[3]+total[4]+total[7]-total[5]-total[6]-total[8] {
		t.Errorf("the books do not balance: %v", total)
	}
	// As of the day before, nothing.
	_, before, err := accounting.Balances(ctx, pool, a.ws, day.AddDate(0, 0, -1))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range before {
		if g.Total != 0 {
			t.Errorf("group %d had %d the day before", g.Group, g.Total)
		}
	}
}

func TestChartSubaccountsAndArchival(t *testing.T) {
	pool := booksPool(t, "books_chart_manage")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// A custom subaccount under Rent, renamed; its ID stays.
	storage, err := accounting.CreateAccount(ctx, pool, a.ws, owner, accounting.Account{Code: "6151", Name: "Storage rent",
		Group: 6, NormalSide: "debit", ParentID: a.id("6150")})
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.RenameAccount(ctx, pool, a.ws, owner, storage.ID, "Storage unit rent"); err != nil {
		t.Fatal(err)
	}
	unit, err := accounting.CreateAccount(ctx, pool, a.ws, owner, accounting.Account{Code: "6151.1", Name: "Unit 4",
		Group: 6, NormalSide: "debit", ParentID: storage.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Duplicate codes, cycles, cross-group and cross-shop parents are refused.
	if _, err := accounting.CreateAccount(ctx, pool, a.ws, owner, accounting.Account{Code: "6151", Name: "Again", Group: 6, NormalSide: "debit"}); !errors.Is(err, accounting.ErrDuplicateCode) {
		t.Errorf("duplicate code: %v", err)
	}
	if err := accounting.SetParent(ctx, pool, a.ws, owner, a.id("6150"), unit.ID); !errors.Is(err, accounting.ErrParentCycle) {
		t.Errorf("cycle through a grandchild: %v", err)
	}
	if err := accounting.SetParent(ctx, pool, a.ws, owner, storage.ID, storage.ID); err == nil {
		t.Error("an account became its own parent")
	}
	if err := accounting.SetParent(ctx, pool, a.ws, owner, storage.ID, a.id("1110")); !errors.Is(err, accounting.ErrParentGroup) {
		t.Errorf("parent in another group: %v", err)
	}
	if err := accounting.SetParent(ctx, pool, a.ws, owner, storage.ID, b.id("6150")); !errors.Is(err, accounting.ErrParentGroup) {
		t.Errorf("parent in another shop: %v", err)
	}
	if _, err := accounting.CreateAccount(ctx, pool, a.ws, owner, accounting.Account{Code: "bad code!", Name: "x", Group: 6, NormalSide: "debit"}); !errors.Is(err, accounting.ErrBadAccount) {
		t.Errorf("bad code: %v", err)
	}

	// Postings to the parent and both levels of subaccounts.
	post := func(key string, account, cents int64) {
		t.Helper()
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: key, Lines: []accounting.Line{
			{AccountID: account, DebitCents: cents}, {AccountID: a.id("1110"), CreditCents: cents}}}); err != nil {
			t.Fatal(err)
		}
	}
	post("rent", a.id("6150"), 150000)
	post("storage", storage.ID, 20000)
	post("unit", unit.ID, 5000)

	accounts, groups, err := accounting.Balances(ctx, pool, a.ws, day)
	if err != nil {
		t.Fatal(err)
	}
	var rent, sto accounting.AccountBalance
	var sumOwn, sumRollups int64
	for _, x := range accounts {
		switch x.ID {
		case a.id("6150"):
			rent = x
		case storage.ID:
			sto = x
		}
		if x.Group == 6 {
			sumOwn += x.Own
			sumRollups += x.Rollup
		}
	}
	if rent.Own != 150000 || rent.Rollup != 175000 || sto.Own != 20000 || sto.Rollup != 25000 || sto.Name != "Storage unit rent" {
		t.Errorf("rent own %d rollup %d; storage own %d rollup %d %q", rent.Own, rent.Rollup, sto.Own, sto.Rollup, sto.Name)
	}
	var expenses int64
	for _, g := range groups {
		if g.Group == 6 {
			expenses = g.Total
		}
	}
	lines, err := accounting.GroupLines(ctx, pool, a.ws, 6, day)
	if err != nil {
		t.Fatal(err)
	}
	if expenses != 175000 || lines != 175000 || sumOwn != 175000 {
		t.Errorf("group 6 total %d, lines %d, sum of own %d; want 175000", expenses, lines, sumOwn)
	}
	if sumRollups == expenses {
		t.Error("summing rollups should double count; the check is not checking")
	}

	// Used accounts can't be deleted or change identity; archival keeps
	// history and blocks new postings.
	if err := accounting.DeleteAccount(ctx, pool, a.ws, owner, unit.ID); !errors.Is(err, accounting.ErrAccountInUse) {
		t.Errorf("deleted a used account: %v", err)
	}
	if err := accounting.DeleteAccount(ctx, pool, a.ws, owner, a.id("6140")); err != nil {
		t.Errorf("deleting an unused starter account: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE accounting_accounts SET code = '9999' WHERE id = $1`, storage.ID); err == nil {
		t.Error("changed a used account's code")
	}
	if _, err := pool.Exec(ctx, `UPDATE accounting_accounts SET normal_side = 'credit' WHERE id = $1`, storage.ID); err == nil {
		t.Error("changed a used account's normal side")
	}
	if err := accounting.ArchiveAccount(ctx, pool, a.ws, owner, unit.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: a.ws, Date: day, SourceKey: "after-archive", Lines: []accounting.Line{
		{AccountID: unit.ID, DebitCents: 100}, {AccountID: a.id("1110"), CreditCents: 100}}}); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("posted to an archived account: %v", err)
	}
	after, _, err := accounting.Balances(ctx, pool, a.ws, day)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range after {
		if x.ID == unit.ID && (x.Own != 5000 || x.Active) {
			t.Errorf("archived account: own %d, active %v", x.Own, x.Active)
		}
	}

	// Only the business's owners and admins change its chart.
	clerk, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, "clerk@chart.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, a.ws, clerk.ID); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"member creates": func() error {
			_, err := accounting.CreateAccount(ctx, pool, a.ws, int64(clerk.ID), accounting.Account{Code: "6152", Name: "x", Group: 6, NormalSide: "debit"})
			return err
		}(),
		"member renames":      accounting.RenameAccount(ctx, pool, a.ws, int64(clerk.ID), storage.ID, "Mine"),
		"other owner archive": accounting.ArchiveAccount(ctx, pool, a.ws, int64(b.owner.ID), storage.ID),
	} {
		if !errors.Is(err, accounting.ErrNotApprover) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An owner can't reach another shop's account through their own.
	if err := accounting.RenameAccount(ctx, pool, a.ws, owner, b.id("6150"), "Taken"); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("renamed another shop's account: %v", err)
	}
}
