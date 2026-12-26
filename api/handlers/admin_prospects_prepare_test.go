package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/prospectimport"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRestrictedCategory(t *testing.T) {
	for cat, want := range map[string]bool{
		"Smoke shop": true, "Market: groceries, provisions, wine and beer": true,
		"Pizza restaurant and beer garden": true, "Ethiopian grocery": false,
		"Grocery and taqueria": false, "Barber": false, "": false,
	} {
		if got := restrictedCategory(cat); got != want {
			t.Errorf("%q: got %v want %v", cat, got, want)
		}
		pkg := buildProspectPackage(repository.ProspectPreview{Name: "x", Address: "y", Category: cat}, false, nil, "")
		if pkg.Restricted != want {
			t.Errorf("%q: package restricted %v", cat, pkg.Restricted)
		}
	}
}

// syntheticDraft is the synthetic test business, at an address unique to
// the calling test so tests never share a prospect identity.
func syntheticDraft(t *testing.T, where string) (prospectimport.Draft, []byte) {
	t.Helper()
	raw, err := os.ReadFile("../../internal/prospectimport/testdata/synthetic-market.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := prospectimport.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	d.Address = where + ", Springfield, ZZ 00000"
	b, _ := json.Marshal(d)
	return d, b
}

// cleanProspects removes the test's prospects before and after it runs.
func cleanProspects(t *testing.T, pool *pgxpool.Pool, ctx context.Context, ds ...prospectimport.Draft) {
	t.Helper()
	keys := []string{}
	for _, d := range ds {
		keys = append(keys, d.Identity())
	}
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE prospect_key = ANY($1)`, keys)
		_, _ = pool.Exec(ctx, `DELETE FROM workspaces w USING storefronts s WHERE s.workspace_id=w.id AND w.unclaimed AND w.name='Example Corner Market' AND s.pickup_address = ANY($1)`, addresses(ds))
	}
	clean()
	t.Cleanup(clean)
}

func addresses(ds []prospectimport.Draft) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d.Address)
	}
	return out
}

func countRows(t *testing.T, pool *pgxpool.Pool, ctx context.Context, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A reviewed draft is uploaded from a private source and prepared once,
// privately, with nothing priced, published or sent.
func TestAdminProspectsPrepareFromUpload(t *testing.T) {
	pool, ctx := prospectPool(t)
	auditStart := prospectAuditStart(t, pool)
	mux := prospectMux(pool)
	d, raw := syntheticDraft(t, "1 Upload Way")
	other, otherRaw := syntheticDraft(t, "2 Upload Way")
	cleanProspects(t, pool, ctx, d, other)
	one := func(q string, args ...any) int { return countRows(t, pool, ctx, q, args...) }

	list := prospectDo(mux, prospectAdmin, "GET", "/admin/prospects", nil)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `action="/admin/prospects/prepare" enctype="multipart/form-data"`) {
		t.Fatalf("list: %d", list.Code)
	}
	form := func(b []byte) url.Values { return url.Values{"draft_json": {string(b)}} }
	if w := prospectDo(mux, "owner@example.test", "POST", "/admin/prospects/prepare", form(raw)); w.Code != http.StatusNotFound {
		t.Fatalf("non-admin: %d", w.Code)
	}
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/prepare", form([]byte(`{"Name":"x"}`))); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid draft: %d", w.Code)
	}

	w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/prepare", form(raw))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("prepare: %d %s", w.Code, w.Body.String())
	}
	var ws int
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE prospect_key=$1 AND unclaimed`, d.Identity()).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("msg=prepared-%d-with-%d-items", ws, len(d.Menu)); !strings.Contains(w.Header().Get("Location"), want) {
		t.Fatalf("redirect %q, want %q", w.Header().Get("Location"), want)
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, ws); n != len(d.Menu) {
		t.Fatalf("products %d, want %d", n, len(d.Menu))
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1 AND (price<>0 OR online_price IS NOT NULL OR online_published)`, ws); n != 0 {
		t.Fatalf("%d products priced or published", n)
	}
	if n := one(`SELECT count(*) FROM storefronts WHERE workspace_id=$1 AND enabled`, ws); n != 0 {
		t.Fatal("storefront enabled")
	}
	if n := one(`SELECT count(*) FROM ownership_claims WHERE workspace_id=$1`, ws); n != 0 {
		t.Fatal("an owner claim was made")
	}
	if n := one(`SELECT count(*) FROM prospect_audit WHERE id > $3 AND workspace_id=$1 AND admin_email=$2 AND action IN ('create','import_draft')`, ws, prospectAdmin, auditStart); n != 2 {
		t.Fatalf("audit rows %d, want 2", n)
	}
	if n := one(`SELECT count(*) FROM workspaces WHERE id=$1 AND time_zone='America/Chicago' AND industry=$2`, ws, d.Category); n != 1 {
		t.Fatal("profile not set from the draft")
	}

	// Preparing it again opens the same workspace and adds nothing, even
	// after an admin renames it.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET name='Renamed by admin' WHERE id=$1`, ws); err != nil {
		t.Fatal(err)
	}
	w = prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/prepare", form(raw))
	if loc := w.Header().Get("Location"); !strings.Contains(loc, fmt.Sprintf("already-prepared-%d-nothing-created-added-0-missing-items", ws)) {
		t.Fatalf("second prepare: %d %q", w.Code, loc)
	}
	if n := one(`SELECT count(*) FROM workspaces WHERE prospect_key=$1`, d.Identity()); n != 1 {
		t.Fatalf("%d workspaces for one business", n)
	}

	// Loading a draft into an existing prospect: only the same business and
	// location, and a re-import adds nothing.
	imp := fmt.Sprintf("/admin/prospects/%d/import-draft", ws)
	if w := prospectDo(mux, prospectAdmin, "POST", imp, form(raw)); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), fmt.Sprintf("imported-0-new-%d-existing", len(d.Menu))) {
		t.Fatalf("re-import: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := prospectDo(mux, prospectAdmin, "POST", imp, form(otherRaw)); w.Code != http.StatusConflict {
		t.Fatalf("another location's draft: %d", w.Code)
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, ws); n != len(d.Menu) {
		t.Fatalf("mismatched import changed products: %d", n)
	}
	var owned int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, industry, time_zone, unclaimed) VALUES ('Owned prepare test','Retail','',false) RETURNING id`).Scan(&owned); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, owned) })
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/import-draft", owned), form(raw)); w.Code != http.StatusNotFound {
		t.Fatalf("import into an owned business: %d", w.Code)
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, owned); n != 0 {
		t.Fatal("import touched an owned business")
	}
}

// An interrupted first preparation leaves nothing behind, and the retry
// prepares the whole business.
func TestPrepareProspectInterruptedRetry(t *testing.T) {
	pool, ctx := prospectPool(t)
	mux := prospectMux(pool)
	d, raw := syntheticDraft(t, "3 Interrupt Way")
	cleanProspects(t, pool, ctx, d)
	one := func(q string, args ...any) int { return countRows(t, pool, ctx, q, args...) }

	// Fail the third product insert of this business, as a crash would.
	if _, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION test_interrupt_prepare() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.name = 'Test Rice (5 lb)' AND NEW.sku LIKE 'PROSPECT-%' THEN
				RAISE EXCEPTION 'simulated interruption';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER test_interrupt_prepare BEFORE INSERT ON products FOR EACH ROW EXECUTE FUNCTION test_interrupt_prepare();`); err != nil {
		t.Fatal(err)
	}
	dropped := false
	drop := func() {
		if !dropped {
			_, _ = pool.Exec(ctx, `DROP TRIGGER IF EXISTS test_interrupt_prepare ON products; DROP FUNCTION IF EXISTS test_interrupt_prepare()`)
			dropped = true
		}
	}
	t.Cleanup(drop)

	form := url.Values{"draft_json": {string(raw)}}
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/prepare", form); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("interrupted prepare: %d", w.Code)
	}
	if n := one(`SELECT count(*) FROM workspaces WHERE prospect_key=$1`, d.Identity()); n != 0 {
		t.Fatal("an interrupted preparation left a workspace behind")
	}
	if n := one(`SELECT count(*) FROM workspaces w JOIN storefronts s ON s.workspace_id=w.id WHERE s.pickup_address=$1`, d.Address); n != 0 {
		t.Fatal("an interrupted preparation left a storefront behind")
	}
	drop()

	w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/prepare", form)
	var ws int
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE prospect_key=$1`, d.Identity()).Scan(&ws); err != nil {
		t.Fatalf("retry: %d %v", w.Code, err)
	}
	if !strings.Contains(w.Header().Get("Location"), fmt.Sprintf("prepared-%d-with-%d-items", ws, len(d.Menu))) {
		t.Fatalf("retry redirect %q", w.Header().Get("Location"))
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, ws); n != len(d.Menu) {
		t.Fatalf("retry restored %d of %d items", n, len(d.Menu))
	}
}

// A workspace left with only some items (by an older release, or a
// hand-created business of the same location) is completed, not skipped.
func TestPrepareProspectCompletesExisting(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "4 Partial Way")
	hand, _ := syntheticDraft(t, "5 Partial Way")
	cleanProspects(t, pool, ctx, d, hand)

	partial := d
	partial.Menu = d.Menu[:2]
	first, err := repository.PrepareProspect(ctx, pool, prospectAdmin, partial)
	if err != nil || first.Resumed || first.Created != 2 {
		t.Fatalf("partial: %+v %v", first, err)
	}
	full, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d)
	if err != nil {
		t.Fatal(err)
	}
	if !full.Resumed || full.ID != first.ID || full.Created != len(d.Menu)-2 || full.Existing != 2 {
		t.Fatalf("complete: %+v", full)
	}

	// A business first typed in by hand takes the draft's identity when its
	// draft is loaded, so preparing it later finds it.
	id, err := repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: hand.Name, Address: hand.Address})
	if err != nil {
		t.Fatal(err)
	}
	if c, _, err := repository.ImportMatchingDraft(ctx, pool, prospectAdmin, id, hand); err != nil || c != len(hand.Menu) {
		t.Fatalf("hand-typed import: %d %v", c, err)
	}
	again, err := repository.PrepareProspect(ctx, pool, prospectAdmin, hand)
	if err != nil || !again.Resumed || again.ID != id {
		t.Fatalf("prepare after hand-typed import: %+v %v", again, err)
	}
}

// Two admins preparing the same business at once get one workspace.
func TestPrepareProspectConcurrent(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "6 Concurrent Way")
	cleanProspects(t, pool, ctx, d)

	const n = 6
	var wg sync.WaitGroup
	results := make([]repository.Prepared, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = repository.PrepareProspect(ctx, pool, prospectAdmin, d)
		}()
	}
	wg.Wait()
	fresh := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("admin %d: %v", i, errs[i])
		}
		if results[i].ID != results[0].ID {
			t.Fatalf("admins got different workspaces: %d and %d", results[i].ID, results[0].ID)
		}
		if !results[i].Resumed {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("%d admins created the business, want 1", fresh)
	}
	if c := countRows(t, pool, ctx, `SELECT count(*) FROM workspaces WHERE prospect_key=$1`, d.Identity()); c != 1 {
		t.Fatalf("%d workspaces", c)
	}
	if c := countRows(t, pool, ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, results[0].ID); c != len(d.Menu) {
		t.Fatalf("%d products, want %d", c, len(d.Menu))
	}
}

// Same name, another location: a separate private workspace each.
func TestPrepareProspectSameNameOtherLocation(t *testing.T) {
	pool, ctx := prospectPool(t)
	a, _ := syntheticDraft(t, "7 North Way")
	b, _ := syntheticDraft(t, "8 South Way")
	cleanProspects(t, pool, ctx, a, b)
	pa, err := repository.PrepareProspect(ctx, pool, prospectAdmin, a)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := repository.PrepareProspect(ctx, pool, prospectAdmin, b)
	if err != nil {
		t.Fatal(err)
	}
	if pa.ID == pb.ID || pa.Resumed || pb.Resumed || pa.Created != len(a.Menu) || pb.Created != len(b.Menu) {
		t.Fatalf("two locations: %+v %+v", pa, pb)
	}
	// Loading one location's draft into the other is refused.
	if _, _, err := repository.ImportMatchingDraft(ctx, pool, prospectAdmin, pa.ID, b); err != repository.ErrDraftMismatch {
		t.Fatalf("cross-location import: %v", err)
	}
}

// A business that has been claimed is not prepared again.
func TestPrepareProspectClaimed(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "9 Claimed Way")
	cleanProspects(t, pool, ctx, d)
	p, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET unclaimed=false WHERE id=$1`, p.ID); err != nil {
		t.Skipf("cannot mark claimed directly here: %v", err)
	}
	if _, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d); err != repository.ErrProspectClaimed {
		t.Fatalf("prepare claimed: %v", err)
	}
}

// A business first typed in by hand is found when its draft is prepared,
// with the same identity rules, instead of a second workspace being made.
func TestPrepareProspectFindsHandTyped(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "10 Hand Way")
	cleanProspects(t, pool, ctx, d)
	// Typed with other case, spacing and punctuation.
	id, err := repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{
		Name: "  example corner MARKET", Address: strings.ToUpper(strings.ReplaceAll(d.Address, ",", " "))})
	if err != nil {
		t.Fatal(err)
	}
	p, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d)
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != id || !p.Resumed || p.Created != len(d.Menu) {
		t.Fatalf("prepare after hand-typed: %+v, want workspace %d", p, id)
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM workspaces WHERE id=$1 AND prospect_key=$2`, id, d.Identity()); n != 1 {
		t.Fatal("hand-typed business did not take the draft's identity")
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM workspaces w JOIN storefronts s ON s.workspace_id=w.id WHERE w.unclaimed AND upper(s.pickup_address)=upper($1) OR w.prospect_key=$2`, strings.ReplaceAll(d.Address, ",", " "), d.Identity()); n != 1 {
		t.Fatalf("%d workspaces for one business", n)
	}
}

// insertUnkeyedProspect makes a prospect the way older releases did: no
// stored identity.
func insertUnkeyedProspect(t *testing.T, pool *pgxpool.Pool, ctx context.Context, name, address string) int {
	t.Helper()
	var id int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, industry, time_zone, unclaimed, created_by) VALUES ($1,'','',true,NULL) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address, public_phone) VALUES ($1,$2,$3,false,$4,'')`, id, fmt.Sprintf("prospect-%d", id), name, address); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, id) })
	return id
}

// matchingWorkspaces counts every workspace for this business and
// location, with or without a stored identity.
func matchingWorkspaces(t *testing.T, pool *pgxpool.Pool, ctx context.Context, d prospectimport.Draft) int {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT w.name, COALESCE(s.pickup_address,''), w.prospect_key FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id WHERE w.prospect_key=$1 OR (w.prospect_key IS NULL AND w.name ILIKE '%example%')`, d.Identity())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name, addr string
		var key *string
		if err := rows.Scan(&name, &addr, &key); err != nil {
			t.Fatal(err)
		}
		if (key != nil && *key == d.Identity()) || (key == nil && prospectimport.IdentityOf(name, addr) == d.Identity()) {
			n++
		}
	}
	return n
}

// Two hand-typed businesses with the draft's identity: nothing is made, and
// the admin is told to pick one.
func TestPrepareProspectAmbiguous(t *testing.T) {
	pool, ctx := prospectPool(t)
	mux := prospectMux(pool)
	d, raw := syntheticDraft(t, "11 Twin Way")
	cleanProspects(t, pool, ctx, d)
	for range 2 {
		insertUnkeyedProspect(t, pool, ctx, d.Name, d.Address)
	}
	if _, _, err := repository.CreateOrFindProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: d.Name, Address: d.Address}); err != repository.ErrAmbiguousProspect {
		t.Fatalf("ambiguous create: %v", err)
	}
	if _, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d); err != repository.ErrAmbiguousProspect {
		t.Fatalf("ambiguous prepare: %v", err)
	}
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/prepare", url.Values{"draft_json": {string(raw)}}); w.Code != http.StatusConflict {
		t.Fatalf("ambiguous prepare by form: %d", w.Code)
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM workspaces WHERE prospect_key=$1`, d.Identity()); n != 0 {
		t.Fatal("an ambiguous prepare picked a workspace")
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.pickup_address=$1`, d.Address); n != 0 {
		t.Fatal("an ambiguous prepare loaded items")
	}
}

// An owner's business with the draft's name and address is never prepared.
func TestPrepareProspectHandTypedClaimed(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "12 Owned Way")
	cleanProspects(t, pool, ctx, d)
	id, err := repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: d.Name, Address: d.Address})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, id) })
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET unclaimed=false WHERE id=$1`, id); err != nil {
		t.Skipf("cannot mark claimed directly here: %v", err)
	}
	if _, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d); err != repository.ErrProspectClaimed {
		t.Fatalf("prepare over an owned business: %v", err)
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, id); n != 0 {
		t.Fatal("prepare loaded items into an owned business")
	}
}

// Typing a business in by hand while its draft is prepared ends with the
// draft's items in exactly one keyed workspace.
func TestPrepareProspectWhileTypedByHand(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "13 Race Way")
	cleanProspects(t, pool, ctx, d)
	var wg sync.WaitGroup
	var perr, cerr error
	var p repository.Prepared
	var cid int
	wg.Add(2)
	go func() { defer wg.Done(); p, perr = repository.PrepareProspect(ctx, pool, prospectAdmin, d) }()
	go func() {
		defer wg.Done()
		cid, cerr = repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: d.Name, Address: d.Address})
	}()
	wg.Wait()
	if perr != nil || cerr != nil {
		t.Fatalf("prepare %v, create %v", perr, cerr)
	}
	if cid != p.ID {
		t.Fatalf("prepare %d and create %d made two workspaces", p.ID, cid)
	}
	if n := matchingWorkspaces(t, pool, ctx, d); n != 1 {
		t.Fatalf("%d workspaces match the business", n)
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, p.ID); n != len(d.Menu) {
		t.Fatalf("%d products, want %d", n, len(d.Menu))
	}
}

// Typing a business in by hand after it was prepared reuses it and says so.
func TestCreateProspectAfterPrepare(t *testing.T) {
	pool, ctx := prospectPool(t)
	mux := prospectMux(pool)
	d, _ := syntheticDraft(t, "14 Reverse Way")
	cleanProspects(t, pool, ctx, d)
	p, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d)
	if err != nil {
		t.Fatal(err)
	}
	id, reused, err := repository.CreateOrFindProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: d.Name, Address: d.Address})
	if err != nil || !reused || id != p.ID {
		t.Fatalf("create after prepare: %d %v %v, want %d reused", id, reused, err, p.ID)
	}
	w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects", url.Values{"name": {strings.ToLower(d.Name)}, "address": {d.Address}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.Contains(loc, fmt.Sprintf("already-exists-%d-nothing-created", p.ID)) {
		t.Fatalf("form create after prepare: %d %q", w.Code, loc)
	}
	if n := matchingWorkspaces(t, pool, ctx, d); n != 1 {
		t.Fatalf("%d workspaces match the business", n)
	}
	// A legacy workspace without a stored identity is found too.
	legacy, _ := syntheticDraft(t, "15 Legacy Way")
	cleanProspects(t, pool, ctx, legacy)
	old := insertUnkeyedProspect(t, pool, ctx, legacy.Name, legacy.Address)
	if id, reused, err := repository.CreateOrFindProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: legacy.Name, Address: legacy.Address}); err != nil || !reused || id != old {
		t.Fatalf("create over legacy: %d %v %v, want %d", id, reused, err, old)
	}
}

// A lock someone holds on an unrelated business never holds up preparing a
// business whose name has no Latin letters or digits.
func TestPrepareProspectNotBlockedByUnrelatedLock(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "16 Script Way")
	d.Name = "测试商店"
	cleanProspects(t, pool, ctx, d)
	unrelated := insertUnkeyedProspect(t, pool, ctx, "Unrelated Locked Shop", "1 Elsewhere Road")
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT id FROM workspaces WHERE id=$1 FOR UPDATE`, unrelated); err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	p, err := repository.PrepareProspect(deadline, pool, prospectAdmin, d)
	if err != nil {
		t.Fatalf("prepare while an unrelated row is locked: %v", err)
	}
	if p.Created != len(d.Menu) {
		t.Fatalf("%+v", p)
	}
}

// A legacy row reused by manual entry keeps its new identity, so a later
// rename does not hide it from the draft.
func TestLegacyReuseThenRename(t *testing.T) {
	pool, ctx := prospectPool(t)
	d, _ := syntheticDraft(t, "17 Legacy Rename Way")
	cleanProspects(t, pool, ctx, d)
	old := insertUnkeyedProspect(t, pool, ctx, d.Name, d.Address)
	id, reused, err := repository.CreateOrFindProspect(ctx, pool, prospectAdmin, repository.ProspectInput{Name: d.Name, Address: d.Address})
	if err != nil || !reused || id != old {
		t.Fatalf("reuse: %d %v %v, want %d", id, reused, err, old)
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM workspaces WHERE id=$1 AND prospect_key=$2`, old, d.Identity()); n != 1 {
		t.Fatal("the reused legacy row did not keep its identity")
	}
	if err := repository.EditProspectInfo(ctx, pool, prospectAdmin, old, repository.ProspectInput{Name: "Renamed Legacy Shop", Address: "99 New Address", TimeZone: "America/Chicago"}, nil); err != nil {
		t.Fatal(err)
	}
	p, err := repository.PrepareProspect(ctx, pool, prospectAdmin, d)
	if err != nil || p.ID != old || !p.Resumed {
		t.Fatalf("prepare after rename: %+v %v, want workspace %d", p, err, old)
	}
}
