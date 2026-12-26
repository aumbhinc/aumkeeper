package handlers

// Assignments over HTTP (#1212, #1213): the same answer for an email nobody
// registered, every route closed to everyone it is not for, and what each
// side can still see when it is over.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testAssignments(t *testing.T, pool *pgxpool.Pool) *aum.Assignments {
	t.Helper()
	tools, err := aum.NewRegistry(aum.SaleTools(nil)...)
	if err != nil {
		t.Fatal(err)
	}
	store := aum.NewPGStore(pool)
	return &aum.Assignments{Exec: &aum.Executor{Tools: tools, Store: store}, Store: store}
}

func assignmentMux(t *testing.T) (http.Handler, *aum.Assignments) {
	t.Helper()
	pool, _ := prospectPool(t)
	s := testAssignments(t, pool)
	mux := http.NewServeMux()
	b := NewAssignmentsHandler(s, time.UTC)
	mux.Handle("GET /assignments", b)
	mux.Handle("POST /assignments", b)
	mux.Handle("POST /assignments/{id}/{action}", b)
	mux.Handle("POST /assignments/{id}/deliverables/{n}/{action}", b)
	i := &InfluencerAssignmentsHandler{Assignments: s}
	mux.Handle("GET /influencer/assignments", i)
	mux.Handle("POST /influencer/assignments/{id}/{action}", i)
	mux.Handle("POST /influencer/assignments/{id}/deliverables/{n}/{action}", i)
	return mux, s
}

// newBusiness is a new owner's account with a business.
func newBusiness(t *testing.T, ctx context.Context, tag string) domain.Account {
	t.Helper()
	pool, _ := prospectPool(t)
	acct := newInfluencerUser(t, ctx, tag)
	ws, err := repository.NewAccountRepository(repository.New(pool)).CreateWorkspace(ctx, acct.User.ID, tag, domain.Workspace{Name: "Shop of " + tag})
	if err != nil {
		t.Fatal(err)
	}
	acct.Workspace, acct.Role = &ws, domain.RoleOwner
	return acct
}

func joinBusiness(t *testing.T, ctx context.Context, owner domain.Account, tag, role string) domain.Account {
	t.Helper()
	pool, _ := prospectPool(t)
	acct := newInfluencerUser(t, ctx, tag)
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, owner.Workspace.ID, acct.User.ID, role); err != nil {
		t.Fatal(err)
	}
	acct.Workspace, acct.Role = owner.Workspace, role
	return acct
}

func registerInfluencer(t *testing.T, ctx context.Context, acct domain.Account) {
	t.Helper()
	pool, _ := prospectPool(t)
	if err := repository.RegisterInfluencer(ctx, pool, acct.User.ID, domain.InfluencerInput{DisplayName: "Pro", Classification: "accountant"}); err != nil {
		t.Fatal(err)
	}
	// As opening a sign-in link does.
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, acct.User.ID); err != nil {
		t.Fatal(err)
	}
}

func assignmentFields(email string) url.Values {
	return url.Values{"key": {fmt.Sprintf("test-form-key-%d", time.Now().UnixNano())}, "email": {email}, "title": {"December books"},
		"scope": {"Check the month"}, "deliverables": {"Sales list\r\nQuestions"}, "tool": {aum.ToolRecordSale},
		"ends_on": {time.Now().UTC().AddDate(0, 0, 5).Format(time.DateOnly)}, "consent": {"yes"}}
}

func TestAssignmentAnswerNeverRevealsWhoIsRegistered(t *testing.T) {
	mux, _ := assignmentMux(t)
	_, ctx := prospectPool(t)
	pro, nobody := newInfluencerUser(t, ctx, "known"), fmt.Sprintf("other-%d@example.test", time.Now().UnixNano())
	registerInfluencer(t, ctx, pro)
	answer := func(email string) string {
		owner := newBusiness(t, ctx, "neutral")
		w := influencerDo(mux, owner, "POST", "/assignments", assignmentFields(email), "same-origin")
		page := influencerDo(mux, owner, "GET", w.Header().Get("Location"), nil, "same-origin").Body.String()
		if w.Code != http.StatusSeeOther || !strings.Contains(page, "Waiting for an answer") {
			t.Fatalf("create for %s: %d %s", email, w.Code, page)
		}
		page = strings.ReplaceAll(strings.ReplaceAll(page, email, "EMAIL"), owner.Workspace.Name, "SHOP")
		page = regexp.MustCompile(`name="key" value="[^"]*"`).ReplaceAllString(page, "")
		page = regexp.MustCompile(`(id="a|labelledby="a|/assignments/)\d+`).ReplaceAllString(page, "$1")
		return fmt.Sprint(w.Code, w.Header(), w.Body.String(), page)
	}
	if a, b := answer(pro.User.Email), answer(nobody); a != b {
		t.Errorf("the answers differ:\n%s\n----\n%s", a, b)
	}
}

func TestAssignmentRoutesAreClosedToEveryoneElse(t *testing.T) {
	mux, s := assignmentMux(t)
	pool, ctx := prospectPool(t)
	const same = "same-origin"
	owner, rival := newBusiness(t, ctx, "owner"), newBusiness(t, ctx, "rival")
	admin, member := joinBusiness(t, ctx, owner, "admin", domain.RoleAdmin), joinBusiness(t, ctx, owner, "member", domain.RoleMember)
	pro, other := newInfluencerUser(t, ctx, "pro"), newInfluencerUser(t, ctx, "other")
	registerInfluencer(t, ctx, pro)
	registerInfluencer(t, ctx, other)
	registerInfluencer(t, ctx, owner) // an owner may be an influencer too
	store := domain.Account{User: domain.User{ID: owner.User.ID}, StoreStaffID: 3, Workspace: owner.Workspace, Role: domain.RoleMember}

	// Nobody assigns themselves.
	if w := influencerDo(mux, owner, "POST", "/assignments", assignmentFields(owner.User.Email), same); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("assigning oneself: %d", w.Code)
	}
	// A form sent twice makes one assignment; hostile text stays text.
	form := assignmentFields("  " + strings.ToUpper(pro.User.Email) + " ")
	form.Set("title", `<script>alert(1)</script>`)
	form.Set("scope", `"><img src=x onerror=alert(1)>`)
	for range 2 {
		if w := influencerDo(mux, owner, "POST", "/assignments", form, same); w.Code != http.StatusSeeOther {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
	}
	list, err := s.List(ctx, aum.Actor{WorkspaceID: owner.Workspace.ID, UserID: owner.User.ID})
	if err != nil || len(list) != 1 {
		t.Fatalf("%d assignments, %v", len(list), err)
	}
	id := list[0].ID
	biz, inf := fmt.Sprintf("/assignments/%d", id), fmt.Sprintf("/influencer/assignments/%d", id)
	for who, page := range map[string]string{"owner": influencerDo(mux, owner, "GET", "/assignments", nil, same).Body.String(),
		"influencer": influencerDo(mux, pro, "GET", "/influencer/assignments", nil, same).Body.String()} {
		if strings.Contains(page, "<script>alert") || strings.Contains(page, "<img src=x") || !strings.Contains(page, "&lt;script&gt;alert(1)") {
			t.Errorf("the %s's page does not escape the business's text", who)
		}
	}

	type request struct {
		path string
		form url.Values
	}
	seen := func() string {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT ledger_len FROM influencer_assignments WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(n)
	}
	business := func() []request {
		return []request{{biz + "/end", nil}, {biz + "/rate", url.Values{"rating": {"5"}, "seen": {seen()}}},
			{biz + "/deliverables/1/confirm", url.Values{"seen": {seen()}}}, {biz + "/deliverables/1/dispute", url.Values{"seen": {seen()}, "reason": {"No"}}}}
	}
	influencer := func() []request {
		return []request{{inf + "/accept", url.Values{"terms": {domain.AssignmentTermsVersion}, "agree": {"yes"}}}, {inf + "/decline", nil},
			{inf + "/deliverables/1/deliver", url.Values{"note": {"Done"}, "seen": {seen()}}}, {inf + "/leave", nil}}
	}
	state := func() string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, `SELECT concat_ws('|', status, specialist_id, ledger_len, ledger_head, grant_id) FROM influencer_assignments WHERE id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	refused := func(stage string) {
		t.Helper()
		before := state()
		check := func(who string, acct domain.Account, reqs []request) {
			for _, r := range reqs {
				if w := influencerDo(mux, acct, "POST", r.path, r.form, same); w.Code != http.StatusNotFound {
					t.Errorf("%s: %s POST %s: %d, want 404", stage, who, r.path, w.Code)
				}
			}
		}
		for who, acct := range map[string]domain.Account{"rival owner": rival, "member": member, "influencer": pro, "store PIN": store} {
			check(who, acct, business())
		}
		for who, acct := range map[string]domain.Account{"another influencer": other, "the owner": owner, "admin": admin, "rival owner": rival, "store PIN": store} {
			check(who, acct, influencer())
		}
		check("admin", admin, business()[:2]) // ending and rating are the owner's
		for _, r := range append(business(), influencer()...) {
			acct := owner
			if strings.HasPrefix(r.path, "/influencer") {
				acct = pro
			}
			if w := influencerDo(mux, acct, "POST", r.path, r.form, "cross-site"); w.Code != http.StatusForbidden {
				t.Errorf("%s: cross-site POST %s: %d", stage, r.path, w.Code)
			}
		}
		if after := state(); after != before {
			t.Errorf("%s: a refused request changed it: %s to %s", stage, before, after)
		}
		for who, acct := range map[string]domain.Account{"member": member, "influencer": pro, "store PIN": store} {
			if w := influencerDo(mux, acct, "GET", "/assignments", nil, same); w.Code != http.StatusNotFound {
				t.Errorf("%s: %s sees the business's page: %d", stage, who, w.Code)
			}
		}
		for who, page := range map[string]string{"rival owner": influencerDo(mux, rival, "GET", "/assignments", nil, same).Body.String(),
			"another influencer": influencerDo(mux, other, "GET", "/influencer/assignments", nil, same).Body.String(),
			"the owner":          influencerDo(mux, owner, "GET", "/influencer/assignments", nil, same).Body.String()} {
			if strings.Contains(page, "alert(1)") {
				t.Errorf("%s: %s sees the assignment", stage, who)
			}
		}
	}
	do := func(acct domain.Account, r request, done string) {
		t.Helper()
		if done == "stale" { // the page itself, with what was typed
			if w := influencerDo(mux, acct, "POST", r.path, r.form, same); w.Code != http.StatusConflict {
				t.Fatalf("POST %s: %d, want 409", r.path, w.Code)
			}
			return
		}
		if w := influencerDo(mux, acct, "POST", r.path, r.form, same); !strings.HasSuffix(w.Header().Get("Location"), "done="+done) {
			t.Fatalf("POST %s: %d %q %s, want done=%s", r.path, w.Code, w.Header().Get("Location"), w.Body, done)
		}
	}

	refused("invited")
	do(pro, influencer()[0], "accepted")
	do(pro, influencer()[2], "delivered")
	refused("active")
	// An admin confirms or disputes; a repeated form records nothing.
	dispute := business()[3]
	do(admin, dispute, "disputed")
	do(admin, dispute, "stale")
	do(admin, business()[2], "confirmed")
	do(owner, business()[0], "ended")
	refused("ended")
	do(owner, business()[1], "rated")

	// Afterwards the influencer keeps the title, dates, status and their own
	// note; nothing else the business wrote, nor its name.
	page := influencerDo(mux, pro, "GET", "/influencer/assignments", nil, same).Body.String()
	for _, want := range []string{"&lt;script&gt;alert(1)", "Ended", "Done"} {
		if !strings.Contains(page, want) {
			t.Errorf("the ended assignment lacks %q", want)
		}
	}
	for _, secret := range []string{owner.Workspace.Name, "onerror", "Sales list", "Questions", ">No<", "of 5"} {
		if strings.Contains(page, secret) {
			t.Errorf("the ended assignment still shows %q", secret)
		}
	}
	if page := influencerDo(mux, owner, "GET", "/assignments", nil, same).Body.String(); !strings.Contains(page, "1 disputed at any time") || strings.Contains(page, "does not match its own checks") {
		t.Error("the owner's page lost the dispute, or reports an intact record as changed")
	}

	// Declining is recorded and gives nothing.
	form = assignmentFields(other.User.Email)
	influencerDo(mux, owner, "POST", "/assignments", form, same)
	list, _ = s.List(ctx, aum.Actor{WorkspaceID: owner.Workspace.ID, UserID: owner.User.ID})
	do(other, request{fmt.Sprintf("/influencer/assignments/%d/decline", list[0].ID), nil}, "declined")
	do(other, request{fmt.Sprintf("/influencer/assignments/%d/accept", list[0].ID), url.Values{"terms": {domain.AssignmentTermsVersion}, "agree": {"yes"}}}, "closed")
	var grants int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM aum_access_grants WHERE specialist_id = $1`, other.User.ID).Scan(&grants); err != nil || grants != 0 {
		t.Errorf("declining gave %d grants, %v", grants, err)
	}
}

// Text at the page's own limits fits in Nepali, where a letter is nine bytes
// in a form, and nothing typed is lost when a form is refused.
func TestAssignmentFormsKeepWhatWasTyped(t *testing.T) {
	mux, s := assignmentMux(t)
	_, ctx := prospectPool(t)
	owner, pro := newBusiness(t, ctx, "typed"), newInfluencerUser(t, ctx, "typist")
	registerInfluencer(t, ctx, pro)
	const same = "same-origin"
	line := strings.Repeat("क", 159)
	form := assignmentFields(pro.User.Email)
	form.Set("title", strings.Repeat("क", 120))
	form.Set("scope", strings.Repeat("ख", 2000))
	form.Set("deliverables", strings.TrimSpace(strings.Repeat(line+"\r\n", 10)))
	if w := influencerDo(mux, owner, "POST", "/assignments", form, same); w.Code != http.StatusSeeOther {
		t.Fatalf("Nepali at the limits (%d bytes): %d %s", len(form.Encode()), w.Code, w.Body)
	}
	list, err := s.List(ctx, aum.Actor{WorkspaceID: owner.Workspace.ID, UserID: owner.User.ID})
	if err != nil || len(list) != 1 || len(list[0].Deliverables) != 10 {
		t.Fatalf("saved %+v, %v", list, err)
	}
	id := list[0].ID
	if err := s.Accept(ctx, pro.User.ID, id, domain.AssignmentTermsVersion, true); err != nil {
		t.Fatal(err)
	}

	deliver, dispute := fmt.Sprintf("/influencer/assignments/%d/deliverables/1/deliver", id), fmt.Sprintf("/assignments/%d/deliverables/1/dispute", id)
	refused := func(acct domain.Account, path string, v url.Values, code int, typed string, kept int) {
		t.Helper()
		w := influencerDo(mux, acct, "POST", path, v, same)
		if w.Code != code || strings.Count(w.Body.String(), ">"+typed+"</textarea>") != kept || !strings.Contains(w.Body.String(), `role="alert"`) {
			t.Errorf("POST %s: %d, want %d with %d copies of what was typed", path, w.Code, code, kept)
		}
	}
	note := "Matched <b>every</b> day"
	refused(pro, deliver, url.Values{"note": {note}, "seen": {"7"}}, http.StatusConflict, "Matched &lt;b&gt;every&lt;/b&gt; day", 1)
	if err := s.Deliver(ctx, pro.User.ID, id, 1, note, 1); err != nil {
		t.Fatal(err)
	}
	// The same form sent twice is already saved: it is not offered again.
	refused(pro, deliver, url.Values{"note": {note}, "seen": {"1"}}, http.StatusConflict, "Matched &lt;b&gt;every&lt;/b&gt; day", 0)
	refused(owner, dispute, url.Values{"reason": {strings.Repeat("a", 1001)}, "seen": {"2"}}, http.StatusUnprocessableEntity, strings.Repeat("a", 1001), 1)

	// Too many in an hour: the last form comes back filled in.
	for range assignmentsPerHour {
		influencerDo(mux, owner, "POST", "/assignments", url.Values{}, same)
	}
	form = assignmentFields(pro.User.Email)
	form.Set("scope", "Keep these words")
	refused(owner, "/assignments", form, http.StatusTooManyRequests, "Keep these words", 1)
}
