package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
	"aumkeeper/internal/services"
)

const supportStaff = "staff-1683@aumkeeper.test"

// helpdesk is a station with AumKeeper's staff page for routines (#1683)
// and the owner's support access page mounted.
type helpdesk struct {
	*station
	staff domain.Account // platform staff: a member of no business
	path  string         // the staff page for the owner's business
	repo  *repository.RoutineRepository
}

func newHelpdesk(t *testing.T, schema string) *helpdesk {
	t.Helper()
	s := newStation(t, schema)
	d := &helpdesk{station: s, staff: domain.Account{User: domain.User{ID: 999999, Email: supportStaff}}}
	d.repo = repository.NewRoutineRepository(repository.New(s.pool))
	svc := services.NewRoutineService(d.repo, nil, nil).WithClock(func() time.Time { return s.now })
	h := handlers.NewSupportRoutinesHandler(s.pool, func(e string) bool { return e == supportStaff }, svc)
	s.mux.Handle("GET /admin/prospects/{id}/routines", h)
	s.mux.Handle("POST /admin/prospects/{id}/routines", h)
	s.mux.Handle("/support-access", handlers.NewSupportAccessHandler(s.pool))
	s.mux.Handle("/support-access/", handlers.NewSupportAccessHandler(s.pool))
	d.path = fmt.Sprintf("/admin/prospects/%d/routines", s.owner.Workspace.ID)
	return d
}

// send posts a form from the same site, as a browser on the page does.
func (d *helpdesk) send(acct domain.Account, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return d.serve(acct, req)
}

func (d *helpdesk) grant(scopes ...string) {
	d.t.Helper()
	if rec := d.send(d.owner, "/support-access/grant", url.Values{"scope": scopes, "days": {"7"}, "confirm": {"yes"}}); rec.Code != http.StatusSeeOther {
		d.t.Fatalf("grant %v: %d %s", scopes, rec.Code, rec.Body)
	}
}

func (d *helpdesk) store(night string) url.Values {
	form := url.Values{"do": {"store"}, "place": {"us-la-bossier-city"}, "night": {night}}
	for f := range routines.Features {
		form.Add("has", f)
	}
	return form
}

func (d *helpdesk) times(open, close string) url.Values {
	return url.Values{"do": {"times"}, "shifts": {"06:00, 14:00, 22:00"}, "open": {open}, "close": {close}}
}

func (d *helpdesk) estimated() bool {
	d.t.Helper()
	at, err := d.repo.Estimated(d.ctx, d.owner.Workspace.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	return !at.IsZero()
}

// seen is the fingerprint on the owner's confirm button, as shown now.
func (d *helpdesk) seen() string {
	d.t.Helper()
	m := regexp.MustCompile(`(?s)action="/routines/estimates">.*?name="seen" value="([0-9a-f]{64})"`).FindStringSubmatch(d.get(d.owner, "/routines"))
	if m == nil {
		d.t.Fatal("the owner's page has no confirm button")
	}
	return m[1]
}

// AumKeeper staff prepare a store's routines only with the owner's consent,
// only as estimates and drafts, and never once routines run. The owner
// reads what was estimated, confirms it, and is the one who turns it on.
func TestSupportRoutinesAreEstimatesTheOwnerConfirms(t *testing.T) {
	d := newHelpdesk(t, "e2e_support_routines")
	ws := d.owner.Workspace.ID
	refused := func(when string) {
		t.Helper()
		if code := d.serve(d.staff, httptest.NewRequest(http.MethodGet, d.path, nil)).Code; code != http.StatusNotFound {
			t.Errorf("%s: GET = %d, want 404", when, code)
		}
		for _, f := range []url.Values{d.store(routines.NightTwo), d.times("09:00", "21:00"), {"do": {"prepare"}, "package": {"restaurant"}}} {
			if code := d.send(d.staff, d.path, f).Code; code != http.StatusNotFound {
				t.Errorf("%s: POST %s = %d, want 404", when, f.Get("do"), code)
			}
		}
	}
	untouched := func(when string) {
		t.Helper()
		if n := d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1`, ws) + d.count(`SELECT count(*) FROM routine_settings WHERE workspace_id = $1`, ws) +
			d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action LIKE 'routines%'`, ws); n != 0 {
			t.Fatalf("%s: something was saved or recorded (%d rows)", when, n)
		}
	}

	refused("no grant")
	d.grant("info", "catalog", "design")
	refused("a grant without routines")
	untouched("without the routines scope")

	d.grant("routines")
	if code := d.send(d.owner, d.path, d.store(routines.NightOne)).Code; code != http.StatusNotFound {
		t.Errorf("someone who is not staff: %d, want 404", code)
	}
	req := httptest.NewRequest(http.MethodPost, d.path, strings.NewReader(d.store(routines.NightOne).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if code := d.serve(d.staff, req).Code; code != http.StatusForbidden {
		t.Errorf("a form from another site: %d, want 403", code)
	}
	other := fmt.Sprintf("/admin/prospects/%d/routines", d.stranger.Workspace.ID)
	if code := d.send(d.staff, other, d.store(routines.NightOne)).Code; code != http.StatusNotFound {
		t.Errorf("a business that gave no access: %d, want 404", code)
	}
	// What was typed wrong saves nothing and records nothing.
	if code := d.send(d.staff, d.path, url.Values{"do": {"store"}, "night": {routines.NightOne}}).Code; code != http.StatusBadRequest {
		t.Errorf("a store with nothing ticked: %d, want 400", code)
	}
	if code := d.send(d.staff, d.path, url.Values{"do": {"times"}, "shifts": {"25:00"}}).Code; code != http.StatusBadRequest {
		t.Errorf("a time that does not exist: %d, want 400", code)
	}
	if code := d.send(d.staff, d.path, url.Values{"do": {"approve"}}).Code; code != http.StatusBadRequest {
		t.Errorf("an action the page does not have: %d, want 400", code)
	}
	untouched("after refused forms")

	// The three things staff can do.
	for _, f := range []url.Values{d.store(routines.NightOne), d.times("05:00", "17:00"), {"do": {"prepare"}, "package": {"gas-station-kitchen-24h"}}} {
		if rec := d.send(d.staff, d.path, f); rec.Code != http.StatusSeeOther {
			t.Fatalf("staff %s: %d %s", f.Get("do"), rec.Code, rec.Body)
		}
	}
	drafts := d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND status = 'draft' AND created_by IS NULL`, ws)
	if drafts == 0 || d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND status <> 'draft'`, ws) != 0 {
		t.Fatalf("staff prepared %d drafts, and something that is not a draft", drafts)
	}
	if !d.estimated() {
		t.Fatal("answers staff entered are not marked as estimates")
	}
	for _, action := range []string{"routines_store_estimated", "routines_times_estimated", "routines_prepared"} {
		if n := d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action = $2 AND admin_email = $3 AND detail->>'delegated' = 'true'`, ws, action, supportStaff); n != 1 {
			t.Errorf("%s recorded %d times, want 1", action, n)
		}
	}
	staffPage := d.get(d.staff, d.path)
	if !strings.Contains(staffPage, fmt.Sprintf("%d routines are waiting for the owner", drafts)) || !strings.Contains(staffPage, `value="05:00"`) ||
		strings.Contains(staffPage, "/routines/approve") || strings.Contains(staffPage, "Turn them on") {
		t.Error("the staff page must show the drafts and the times, and offer no way to turn anything on")
	}
	// Staff see at once what their estimate means: the kitchen opens at
	// 05:00, an hour before the night shift ends, with one person alone.
	if !strings.Contains(staffPage, "Not safe for one person at night: The kitchen is open while one person is alone") {
		t.Error("the staff page must say what one person alone at night cannot do with these times")
	}
	if page := d.get(d.owner, "/support-access"); !strings.Contains(page, "routines_prepared") || !strings.Contains(page, supportStaff) || !strings.Contains(page, `href="/routines"`) {
		t.Error("the owner's support page must show who prepared what, and link to the routines")
	}

	// The owner is shown every answer and can turn nothing on before
	// confirming them. An admin of the business cannot confirm for them.
	page := d.get(d.owner, "/routines")
	for _, want := range []string{"Check what AumKeeper filled in for you", "Shifts start at: 06:00, 14:00, 22:00", "Kitchen: open 05:00 to 17:00",
		"At night: One person, alone", "Where the store is: Louisiana: Bossier City", "It has: "} {
		if !strings.Contains(page, want) {
			t.Errorf("the owner's page lacks %q", want)
		}
	}
	// Getting started (#1428) puts confirming them before turning anything on.
	if confirm, on := strings.Index(page, "Confirm the answers AumKeeper filled in"), strings.Index(page, "Read them, then turn them on"); confirm < 0 || on < confirm {
		t.Errorf("getting started doesn't ask to confirm the answers before turning routines on (%d, %d)", confirm, on)
	}
	if rec := d.post(d.owner, "/routines/approve", d.reviewed()); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "AumKeeper support estimated") {
		t.Fatalf("approval before confirming: %d", rec.Code)
	}
	if _, err := d.repo.Approve(d.ctx, ws, d.owner.User.ID, math.MaxInt32, "", d.now); !errors.Is(err, repository.ErrEstimatesUnconfirmed) {
		t.Fatalf("the repository turned routines on over unconfirmed estimates: %v", err)
	}
	seen := d.seen()
	if rec := d.post(d.admin, "/routines/estimates", url.Values{"seen": {seen}}); rec.Code != http.StatusUnprocessableEntity || !d.estimated() {
		t.Fatalf("an admin confirmed the owner's answers: %d", rec.Code)
	}
	if d.post(d.stranger, "/routines/estimates", url.Values{"seen": {seen}}); !d.estimated() {
		t.Fatal("the owner of another business confirmed these answers")
	}
	if strings.Contains(d.get(d.admin, "/routines"), `action="/routines/estimates"`) {
		t.Error("an admin is offered the owner's confirm button")
	}

	// Staff change an answer after the owner opened the page: the owner's
	// old page confirms nothing.
	if rec := d.send(d.staff, d.path, d.times("06:00", "18:00")); rec.Code != http.StatusSeeOther {
		t.Fatalf("staff change the times again: %d %s", rec.Code, rec.Body)
	}
	if rec := d.post(d.owner, "/routines/estimates", url.Values{"seen": {seen}}); rec.Code != http.StatusUnprocessableEntity || !d.estimated() {
		t.Fatalf("an old page confirmed answers the owner never read: %d", rec.Code)
	}
	// The owner corrects the kitchen hours themselves, then confirms.
	if rec := d.post(d.owner, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {"06:00"}, "close": {"17:00"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("owner saves times: %d %s", rec.Code, rec.Body)
	}
	if !d.estimated() {
		t.Fatal("saving times confirmed the store's answers too, which the owner was not asked about")
	}
	if rec := d.post(d.owner, "/routines/estimates", url.Values{"seen": {d.seen()}}); rec.Header().Get("Location") != "/routines?msg=confirmed" || d.estimated() {
		t.Fatalf("owner confirms: %d %s", rec.Code, rec.Body)
	}
	if page := d.get(d.owner, "/routines"); strings.Contains(page, "Check what AumKeeper filled in for you") || strings.Contains(page, "Confirm the answers AumKeeper filled in") {
		t.Error("the estimate notice or its step stays after the owner confirmed")
	}
	// Who confirmed, and whose estimate it was, stays on record, and the
	// record of a change keeps what was there before it.
	if n := d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action = 'routines_estimates_confirmed' AND admin_email = $2 AND detail->>'estimated_by' = $3`,
		ws, d.owner.User.Email, supportStaff); n != 1 {
		t.Errorf("the owner's confirmation is recorded %d times, want 1", n)
	}
	if page := d.get(d.owner, "/support-access"); !strings.Contains(page, "routines_estimates_confirmed") {
		t.Error("the owner's support page does not show their confirmation")
	}
	if n := d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action = 'routines_times_estimated' AND detail->>'kitchen' = '06:00-18:00' AND detail->'was'->>'kitchen' = '05:00-17:00'`, ws); n != 1 {
		t.Errorf("the record of the changed times does not keep the old ones (%d)", n)
	}

	// Staff touch them again: the owner is asked again.
	if rec := d.send(d.staff, d.path, d.store(routines.NightOne)); rec.Code != http.StatusSeeOther || !d.estimated() {
		t.Fatalf("a later staff change is not an estimate: %d", rec.Code)
	}
	if rec := d.post(d.owner, "/routines/estimates", url.Values{"seen": {d.seen()}}); rec.Header().Get("Location") != "/routines?msg=confirmed" {
		t.Fatalf("owner confirms again: %d %s", rec.Code, rec.Body)
	}

	// Only now, and only the owner, turns them on.
	if rec := d.post(d.owner, "/routines/approve", d.reviewed()); rec.Header().Get("Location") != "/routines?msg=approved" {
		t.Fatalf("owner turns them on: %d %s", rec.Code, d.get(d.owner, "/routines"))
	}
	running := d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND status = 'active'`, ws)
	if running == 0 {
		t.Fatal("nothing runs after the owner's approval")
	}

	// Once routines run, staff change nothing, with the grant still on.
	before := d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1`, ws)
	for _, f := range []url.Values{d.store(routines.NightTwo), d.times("09:00", "21:00"), {"do": {"prepare"}, "package": {"restaurant"}}} {
		if code := d.send(d.staff, d.path, f).Code; code != http.StatusConflict {
			t.Errorf("staff %s while routines run: %d, want 409", f.Get("do"), code)
		}
	}
	if d.estimated() || d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1`, ws) != before ||
		d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND status = 'active'`, ws) != running ||
		d.count(`SELECT kitchen_to FROM routine_settings WHERE workspace_id = $1`, ws) != 17*60 {
		t.Fatal("staff changed a business whose routines run")
	}
	if page := d.get(d.staff, d.path); !strings.Contains(page, "This business has routines that are on or paused") || strings.Contains(page, `name="do"`) {
		t.Error("the staff page must say routines run and offer no form")
	}

	d.send(d.owner, "/support-access/revoke", url.Values{})
	refused("after the owner revoked")
	d.grant("routines")
	d.exec(`UPDATE support_delegations SET granted_at = now() - interval '1 hour', expires_at = now() - interval '1 second' WHERE workspace_id = $1 AND revoked_at IS NULL`, ws)
	refused("after the grant expired")
}

// A save that staff start while the owner is revoking waits for the
// revoke, and then saves nothing. And a business nobody has claimed yet
// needs no grant, as with its other pages.
func TestSupportRoutinesRevokeWinsAndUnclaimed(t *testing.T) {
	d := newHelpdesk(t, "e2e_support_routines_revoke")
	ws := d.owner.Workspace.ID
	d.grant("routines")

	tx, err := d.pool.Begin(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(d.ctx)
	// What RevokeDelegation does first.
	if _, err := tx.Exec(d.ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, ws); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- d.send(d.staff, d.path, d.store(routines.NightOne)).Code }()
	select {
	case code := <-done:
		t.Fatalf("a staff save did not wait for the revoke in progress: %d", code)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := tx.Exec(d.ctx, `UPDATE support_delegations SET revoked_at = now(), revoked_by_user_id = $2 WHERE workspace_id = $1 AND revoked_at IS NULL`, ws, d.owner.User.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(d.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != http.StatusNotFound {
			t.Fatalf("a staff save after the revoke: %d, want 404", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the staff save never finished")
	}
	if d.count(`SELECT count(*) FROM routine_settings WHERE workspace_id = $1`, ws)+d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action LIKE 'routines%'`, ws) != 0 {
		t.Fatal("a save that lost to a revoke was kept or recorded")
	}

	// An unclaimed business: staff prepare it before any owner exists.
	theirs := d.stranger.Workspace.ID
	d.exec(`UPDATE workspaces SET unclaimed = true WHERE id = $1`, theirs)
	path := fmt.Sprintf("/admin/prospects/%d/routines", theirs)
	if rec := d.send(d.staff, path, d.store(routines.NightOne)); rec.Code != http.StatusSeeOther {
		t.Fatalf("an unclaimed business: %d %s", rec.Code, rec.Body)
	}
	if n := d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action = 'routines_store_estimated' AND detail->>'delegated' = 'false'`, theirs); n != 1 {
		t.Errorf("recorded %d times for the unclaimed business, want 1", n)
	}
	if at, err := d.repo.Estimated(d.ctx, theirs); err != nil || at.IsZero() {
		t.Errorf("the future owner would not be asked to confirm: %v %v", at, err)
	}
}

// A staff save that is cut off keeps nothing: an answer can never be in the
// business without its estimate mark and its record. Here the record cannot
// be written, and the person closes the page while the save waits.
func TestSupportRoutinesCutOffSaveKeepsNothing(t *testing.T) {
	d := newHelpdesk(t, "e2e_support_routines_cut")
	ws := d.owner.Workspace.ID
	d.grant("routines")
	saved := func() int {
		return d.count(`SELECT count(*) FROM routine_settings WHERE workspace_id = $1 AND (features <> '{}' OR shift_starts <> '{}' OR package <> '')`, ws) +
			d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1`, ws)
	}
	cut := func(form url.Values) {
		t.Helper()
		tx, err := d.pool.Begin(d.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(d.ctx)
		if _, err := tx.Exec(d.ctx, `LOCK TABLE prospect_audit IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		ctx, hangUp := context.WithCancel(d.ctx)
		defer hangUp()
		done := make(chan int, 1)
		go func() {
			req := httptest.NewRequest(http.MethodPost, d.path, strings.NewReader(form.Encode())).WithContext(ctx)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			done <- d.serve(d.staff, req).Code
		}()
		select {
		case code := <-done:
			t.Fatalf("%s finished without its record: %d", form.Get("do"), code)
		case <-time.After(400 * time.Millisecond): // the answers are written, the record waits
		}
		hangUp()
		select {
		case code := <-done:
			if code < 500 {
				t.Errorf("%s cut off: %d, want a failure", form.Get("do"), code)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never came back after the hang-up", form.Get("do"))
		}
	}
	for _, f := range []url.Values{d.store(routines.NightOne), d.times("06:00", "17:00")} {
		cut(f)
		if saved() != 0 || d.estimated() || d.count(`SELECT count(*) FROM prospect_audit WHERE workspace_id = $1 AND action LIKE 'routines%'`, ws) != 0 {
			t.Fatalf("a %s save that was cut off left something behind", f.Get("do"))
		}
	}
	// The same saves, not cut off, then a set that is.
	for _, f := range []url.Values{d.store(routines.NightOne), d.times("06:00", "17:00")} {
		if rec := d.send(d.staff, d.path, f); rec.Code != http.StatusSeeOther {
			t.Fatalf("staff %s: %d %s", f.Get("do"), rec.Code, rec.Body)
		}
	}
	cut(url.Values{"do": {"prepare"}, "package": {"gas-station-kitchen-24h"}})
	if n := d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1`, ws); n != 0 {
		t.Fatalf("a set that was cut off left %d drafts", n)
	}
	if !d.estimated() {
		t.Fatal("the answers that were saved lost their estimate mark")
	}
}

// The owner's "Turn them on" waits for a staff save in progress and then
// sees its estimate, instead of turning routines on beside it.
func TestRoutineApprovalWaitsForSupportSave(t *testing.T) {
	d := newHelpdesk(t, "e2e_support_routines_approve")
	ws := d.owner.Workspace.ID
	// The owner sets the store up alone and has the approval page open.
	d.post(d.owner, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {"10:00"}, "close": {"21:00"}})
	d.site()
	d.post(d.owner, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
	shown := d.reviewed()
	if shown.Get("seen") == "" {
		t.Fatal("no drafts to approve")
	}
	upTo := d.count(`SELECT max(id) FROM routines WHERE workspace_id = $1`, ws)

	// What a staff save does: hold the business, then mark its estimate.
	tx, err := d.pool.Begin(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(d.ctx)
	if _, err := tx.Exec(d.ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, ws); err != nil {
		t.Fatal(err)
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := d.repo.Approve(d.ctx, ws, d.owner.User.ID, upTo, shown.Get("seen"), d.now)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("approval did not wait for the staff save: %d %v", r.n, r.err)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := tx.Exec(d.ctx, `UPDATE routine_settings SET estimated_at = now(), estimated_by = $2 WHERE workspace_id = $1`, ws, supportStaff); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(d.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if !errors.Is(r.err, repository.ErrEstimatesUnconfirmed) || r.n != 0 {
			t.Fatalf("approval after the staff save: %d %v, want the estimates refusal", r.n, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("approval never finished")
	}
	if n := d.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND status <> 'draft'`, ws); n != 0 {
		t.Fatalf("%d routines were turned on over an unconfirmed estimate", n)
	}
}
