package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Staff performance: rating finished tasks, the rules for what counts,
// history that survives profile edits, improvement plans with training,
// photos, and owner/admin-only access kept inside the workspace.
func TestStaffPerformanceFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_performance")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	taskSvc := services.NewTaskService(repository.NewTaskRepository(repos))
	perf := services.NewPerformanceService(repository.NewPerformanceRepository(repos), staffRepo, taskSvc, time.UTC)
	r := render.NewRenderer(loadTemplates(t), false)

	alice := newAccount(t, ctx, pool, "alice@example.com")
	alice.Role = domain.RoleOwner
	alice.User.FullName = "Alice Owner"
	bob := newAccount(t, ctx, pool, "bob@example.com")
	bob.Role = domain.RoleOwner
	member := alice
	member.Role = domain.RoleMember

	newStaff := func(acct domain.Account, first, role, email string) int {
		t.Helper()
		s, err := staffSvc.CreateStaff(ctx, domain.Staff{
			WorkspaceID: acct.Workspace.ID, FirstName: first, LastName: "Doe", Role: role,
			Email: email, PhoneNumber: "555-123-4567",
		})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	jane := newStaff(alice, "Jane", "Cashier", "jane@example.com")
	sam := newStaff(alice, "Sam", "Cook", "sam@example.com")
	bobby := newStaff(bob, "Bobby", "Cashier", "bobby@example.com")

	muxFor := func(acct domain.Account) *http.ServeMux {
		mux := http.NewServeMux()
		wrap := func(h http.Handler) http.Handler { return asAccount(acct, h) }
		th := wrap(handlers.NewTasksHandler(r, taskSvc, staffSvc, time.UTC))
		mux.Handle("/tasks", th)
		mux.Handle("POST /tasks/{id}/action", th)
		handlers.NewPerformanceHandler(r, perf).Register(mux, wrap)
		return mux
	}
	send := func(acct domain.Account, req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		muxFor(acct).ServeHTTP(rec, req)
		return rec
	}
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		return send(acct, req)
	}
	upload := func(acct domain.Account, target string, fields map[string]string, pic []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for k, v := range fields {
			mw.WriteField(k, v)
		}
		if pic != nil {
			fw, _ := mw.CreateFormFile("image", "pic.png")
			fw.Write(pic)
		}
		mw.Close()
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		return send(acct, req)
	}
	newTask := func(title string, staffID int, due string) int {
		t.Helper()
		task := domain.Task{WorkspaceID: alice.Workspace.ID, StaffID: staffID, Title: title}
		if due != "" {
			d, _ := time.Parse("2006-01-02", due)
			task.DueDate = &d
		}
		created, err := taskSvc.CreateTask(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	finish := func(id int) {
		t.Helper()
		if err := taskSvc.ApplyAction(ctx, alice.Workspace.ID, id, "done"); err != nil {
			t.Fatal(err)
		}
	}
	rate := func(acct domain.Account, id int, c, q, tm, cons, tr string) *httptest.ResponseRecorder {
		t.Helper()
		return do(acct, http.MethodPost, "/performance/tasks/"+strconv.Itoa(id)+"/review", url.Values{
			"rating_completion": {c}, "rating_quality": {q}, "rating_timeliness": {tm},
			"rating_consistency": {cons}, "rating_training": {tr}, "comment": {"ok"},
		})
	}

	far := time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	t1 := newTask("Count till", jane, far)
	t2 := newTask("Face shelves", jane, "")
	t3 := newTask("Old overdue", jane, "2000-01-03")
	t4 := newTask("Called off", jane, "2000-01-04")
	t5 := newTask("Nobody's", 0, "")
	t6 := newTask("Prep sauce", sam, "")
	t7 := newTask("Not yet rated", jane, "")
	for _, id := range []int{t1, t2, t5, t6, t7} {
		finish(id)
	}

	// Only owners and admins cancel; cancelled tasks can't be finished.
	if loc := do(member, http.MethodPost, "/tasks/"+strconv.Itoa(t4)+"/action", url.Values{"action": {"cancel"}}).Header().Get("Location"); loc != "/tasks?err=task_cancel_forbidden" {
		t.Errorf("member cancel: %q", loc)
	}
	if loc := do(alice, http.MethodPost, "/tasks/"+strconv.Itoa(t4)+"/action", url.Values{"action": {"cancel"}, "reason": {"Supplier closed"}}).Header().Get("Location"); loc != "/tasks?msg=task_cancel" {
		t.Errorf("owner cancel: %q", loc)
	}
	var st, reason string
	pool.QueryRow(ctx, "SELECT status, cancel_reason FROM tasks WHERE id = $1", t4).Scan(&st, &reason)
	if st != "cancelled" || reason != "Supplier closed" {
		t.Errorf("cancelled task: %s %q", st, reason)
	}
	if loc := do(alice, http.MethodPost, "/tasks/"+strconv.Itoa(t4)+"/action", url.Values{"action": {"done"}}).Header().Get("Location"); loc != "/tasks?err=task_closed" {
		t.Errorf("finishing a cancelled task: %q", loc)
	}
	if body := do(alice, http.MethodGet, "/tasks?status=cancelled", nil).Body.String(); !strings.Contains(body, "Called off") || !strings.Contains(body, "Supplier closed") {
		t.Error("cancelled tab should list the task and its reason")
	}

	// Members rate teammates but only see their own scorecard; manager
	// tools stay with owners and admins.
	if rec := do(member, http.MethodGet, "/performance", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Rate your team") || !strings.Contains(rec.Body.String(), "Count till") {
		t.Errorf("member GET /performance: %d", rec.Code)
	}
	if rec := do(member, http.MethodGet, "/performance/staff/"+strconv.Itoa(jane), nil); rec.Code != http.StatusForbidden {
		t.Errorf("member opens someone else's scorecard: %d", rec.Code)
	}
	if rec := do(member, http.MethodGet, "/performance/tasks/"+strconv.Itoa(t1)+"/review", nil); rec.Code != http.StatusOK {
		t.Errorf("member opens a rating form: %d", rec.Code)
	}
	if rec := do(member, http.MethodPost, "/performance/staff/"+strconv.Itoa(jane)+"/feedback", url.Values{"feedback": {"hi"}}); rec.Code != http.StatusForbidden {
		t.Errorf("member adds manager feedback: %d", rec.Code)
	}
	if loc := rate(member, t1, "3", "3", "3", "3", "0").Header().Get("Location"); loc != "/performance?msg=rated" {
		t.Errorf("member rating: %q", loc)
	}
	var byManager bool
	pool.QueryRow(ctx, "SELECT by_manager FROM task_reviews WHERE task_id = $1", t1).Scan(&byManager)
	if byManager {
		t.Error("a member's rating should not count as a manager's")
	}
	// Jane (signed in with her staff email) sees her own scorecard and
	// can't rate her own work; she can rate Sam's.
	janeAcct := member
	janeAcct.User.Email = "jane@example.com"
	if rec := do(janeAcct, http.MethodGet, "/performance/staff/"+strconv.Itoa(jane), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Your scorecard") || strings.Contains(rec.Body.String(), "Start an improvement plan") {
		t.Errorf("Jane's own scorecard: %d", rec.Code)
	}
	if rec := rate(janeAcct, t1, "5", "5", "5", "5", "0"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "your own task") {
		t.Errorf("Jane rates her own task: %d", rec.Code)
	}
	if rec := do(janeAcct, http.MethodGet, "/performance/staff/"+strconv.Itoa(sam)+"/rate", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Rate a teammate") {
		t.Errorf("Jane opens Sam's teammate rating: %d", rec.Code)
	}
	if rec := do(janeAcct, http.MethodGet, "/performance/staff/"+strconv.Itoa(jane)+"/rate", nil); !strings.Contains(rec.Body.String(), "rate yourself") {
		t.Errorf("Jane rates herself: %d", rec.Code)
	}

	// Validation and what can be rated.
	if rec := rate(alice, t1, "", "5", "5", "5", "0"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose 1 to 5 stars.") {
		t.Errorf("missing rating: %d", rec.Code)
	}
	if rec := rate(alice, t1, "6", "5", "5", "5", "0"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("out of range rating: %d", rec.Code)
	}
	if rec := rate(alice, t5, "5", "5", "5", "5", "5"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Only tasks assigned") {
		t.Errorf("unassigned task rating: %d", rec.Code)
	}
	if rec := rate(alice, t3, "5", "5", "5", "5", "5"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "once they are marked done") {
		t.Errorf("open task rating: %d", rec.Code)
	}
	if rec := rate(bob, t1, "5", "5", "5", "5", "5"); rec.Code != http.StatusNotFound {
		t.Errorf("cross-workspace rating: %d", rec.Code)
	}

	// Ratings: training "not applicable" is left out of the overall.
	if loc := rate(alice, t1, "5", "5", "5", "5", "0").Header().Get("Location"); loc != "/performance/staff/"+strconv.Itoa(jane)+"?msg=reviewed" {
		t.Fatalf("rate t1: %q", loc)
	}
	rate(alice, t2, "2", "2", "2", "2", "2")
	rate(alice, t6, "4", "4", "4", "4", "4")
	var overall float64
	var training *int
	pool.QueryRow(ctx, "SELECT overall::float8, training FROM task_reviews WHERE task_id = $1", t1).Scan(&overall, &training)
	if overall != 5 || training != nil {
		t.Errorf("t1 review: overall %v training %v", overall, training)
	}
	// Re-rating replaces the review instead of adding one.
	rate(alice, t2, "3", "2", "2", "2", "1")
	var reviews int
	pool.QueryRow(ctx, "SELECT count(*) FROM task_reviews").Scan(&reviews)
	if reviews != 3 {
		t.Errorf("want 3 reviews, got %d", reviews)
	}

	// The dashboard: averages use only submitted reviews; cancelled and
	// unassigned tasks are not counted.
	all, _ := perf.ResolvePeriod(ctx, "all", "", "")
	d, err := perf.Dashboard(ctx, alice.Workspace.ID, all, "")
	if err != nil {
		t.Fatal(err)
	}
	if d.ActiveStaff != 2 || d.Totals.Assigned != 5 || d.Totals.Completed != 4 || d.Totals.Overdue != 1 || d.Totals.Cancelled != 1 {
		t.Errorf("totals: staff %d %+v", d.ActiveStaff, d.Totals)
	}
	janeOverall := (5.0 + 2.0) / 2 // t2 re-rated: 3,2,2,2,1 → 2.0
	if d.Reviews != 3 || math.Abs(d.Average-(5+2+4)/3.0) > 0.01 {
		t.Errorf("average %.3f from %d reviews", d.Average, d.Reviews)
	}
	if d.AwaitingReview != 1 {
		t.Errorf("awaiting review: %d (unassigned tasks should not count)", d.AwaitingReview)
	}
	if len(d.Leaderboard) != 2 || d.Leaderboard[0].Staff.ID != sam || d.Leaderboard[0].Rank != 1 ||
		d.Leaderboard[1].Staff.ID != jane || math.Abs(d.Leaderboard[1].Ratings.Overall-janeOverall) > 0.01 {
		t.Errorf("leaderboard: %+v", d.Leaderboard)
	}
	if j := d.Leaderboard[1]; j.Tasks.Assigned != 4 || j.Tasks.Completed != 3 || j.Tasks.Overdue != 1 || j.Ratings.Reviews != 2 {
		t.Errorf("jane: %+v %+v", j.Tasks, j.Ratings)
	}
	cooks, _ := perf.Dashboard(ctx, alice.Workspace.ID, all, "Cook")
	if len(cooks.Leaderboard) != 1 || cooks.Leaderboard[0].Staff.ID != sam {
		t.Errorf("position filter: %+v", cooks.Leaderboard)
	}
	old, _ := perf.ResolvePeriod(ctx, "custom", "2000-01-01", "2000-01-31")
	if past, _ := perf.Dashboard(ctx, alice.Workspace.ID, old, ""); past.Reviews != 0 || past.Totals.Overdue != 1 || past.Totals.Cancelled != 1 {
		t.Errorf("custom range: %d reviews %+v", past.Reviews, past.Totals)
	}
	page := do(alice, http.MethodGet, "/performance?period=all", nil).Body.String()
	for _, want := range []string{"Leaderboard", "Jane Doe", "Sam Doe", "1 task to rate"} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}

	// History keeps the name and position from when it was rated.
	if _, err := pool.Exec(ctx, "UPDATE staff SET first_name = 'Janet', job_role = 'Supervisor' WHERE id = $1", jane); err != nil {
		t.Fatal(err)
	}
	var snapName, snapRole string
	pool.QueryRow(ctx, "SELECT staff_name, job_role FROM task_reviews WHERE task_id = $1", t1).Scan(&snapName, &snapRole)
	if snapName != "Jane Doe" || snapRole != "Cashier" {
		t.Errorf("review snapshot changed: %q %q", snapName, snapRole)
	}
	card := do(alice, http.MethodGet, "/performance/staff/"+strconv.Itoa(jane), nil)
	for _, want := range []string{"Janet Doe", "Supervisor", "As Cashier", "Count till", "Not yet rated"} {
		if !strings.Contains(card.Body.String(), want) {
			t.Errorf("scorecard missing %q", want)
		}
	}
	if rec := do(alice, http.MethodGet, "/performance/staff/"+strconv.Itoa(bobby), nil); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace's scorecard: %d", rec.Code)
	}

	// Feedback.
	if rec := do(alice, http.MethodPost, "/performance/staff/"+strconv.Itoa(jane)+"/feedback", url.Values{"feedback": {"  "}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty feedback: %d", rec.Code)
	}
	do(alice, http.MethodPost, "/performance/staff/"+strconv.Itoa(jane)+"/feedback", url.Values{"feedback": {"Great with customers."}})
	if rec := do(bob, http.MethodPost, "/performance/staff/"+strconv.Itoa(jane)+"/feedback", url.Values{"feedback": {"x"}}); rec.Code != http.StatusNotFound {
		t.Errorf("cross-workspace feedback: %d", rec.Code)
	}

	// Improvement plan with training, materials, and measured results.
	if loc := do(alice, http.MethodPost, "/performance/staff/"+strconv.Itoa(jane)+"/plans", url.Values{"notes": {"Shelf standards"}}).Header().Get("Location"); !strings.Contains(loc, "msg=plan") {
		t.Fatalf("start plan: %q", loc)
	}
	var planID int
	pool.QueryRow(ctx, "SELECT id FROM improvement_plans WHERE staff_id = $1", jane).Scan(&planID)
	plan, err := perf.Plan(ctx, alice.Workspace.ID, planID)
	if err != nil || plan.Baseline == nil || math.Abs(*plan.Baseline-janeOverall) > 0.01 || plan.BaselineReviews != 2 {
		t.Fatalf("plan baseline: %+v %v", plan, err)
	}
	pid := strconv.Itoa(planID)
	if rec := do(alice, http.MethodPost, "/performance/plans/"+pid+"/training", url.Values{"title": {""}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty training: %d", rec.Code)
	}
	do(alice, http.MethodPost, "/performance/plans/"+pid+"/training", url.Values{"title": {"Watch shelf video"}, "dueDate": {far}})
	var trainingID int
	var kind string
	var trainee int
	pool.QueryRow(ctx, "SELECT id, kind, staff_id FROM tasks WHERE plan_id = $1", planID).Scan(&trainingID, &kind, &trainee)
	if kind != "training" || trainee != jane {
		t.Fatalf("training task: %q staff %d", kind, trainee)
	}
	if rec := do(alice, http.MethodPost, "/performance/plans/"+pid+"/resources", url.Values{"kind": {"video"}, "title": {"Bad"}, "url": {"javascript:alert(1)"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("javascript link: %d", rec.Code)
	}
	do(alice, http.MethodPost, "/performance/plans/"+pid+"/resources", url.Values{"kind": {"video"}, "title": {"Shelf video"}, "url": {"https://example.com/shelves"}})
	if loc := upload(alice, "/performance/plans/"+pid+"/resources", map[string]string{"kind": "photo", "title": "Good shelf"}, testPNG()).Header().Get("Location"); !strings.Contains(loc, "msg=resource") {
		t.Errorf("photo resource: %q", loc)
	}
	var resID int
	pool.QueryRow(ctx, "SELECT id FROM plan_resources WHERE image IS NOT NULL").Scan(&resID)
	if rec := do(alice, http.MethodGet, "/performance/resources/"+strconv.Itoa(resID)+"/image", nil); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("training photo: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := do(bob, http.MethodGet, "/performance/resources/"+strconv.Itoa(resID)+"/image", nil); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace's training photo: %d", rec.Code)
	}

	// Finish and rate the training: the plan shows the improvement.
	finish(trainingID)
	rate(alice, trainingID, "5", "4", "5", "4", "5")
	plan, _ = perf.Plan(ctx, alice.Workspace.ID, planID)
	if done, total := plan.TrainingDone(); done != 1 || total != 1 {
		t.Errorf("training progress %d/%d", done, total)
	}
	if plan.After == nil || plan.AfterReviews != 1 || *plan.After <= *plan.Baseline {
		t.Errorf("after plan: %v (%d reviews)", plan.After, plan.AfterReviews)
	}
	card = do(alice, http.MethodGet, "/performance/staff/"+strconv.Itoa(jane), nil)
	for _, want := range []string{"Great with customers.", "Shelf standards", "Watch shelf video", "https://example.com/shelves", "since the plan started", "1 / 1"} {
		if !strings.Contains(card.Body.String(), want) {
			t.Errorf("scorecard missing %q", want)
		}
	}
	if d, _ := perf.Dashboard(ctx, alice.Workspace.ID, all, ""); len(d.NeedsImprovement) != 1 || d.NeedsImprovement[0].Staff.ID != jane {
		t.Errorf("open plan should flag jane as needing support: %+v", d.NeedsImprovement)
	}

	if rec := do(bob, http.MethodPost, "/performance/plans/"+pid+"/close", url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("cross-workspace close: %d", rec.Code)
	}
	do(alice, http.MethodPost, "/performance/plans/"+pid+"/close", url.Values{"outcome": {"Shelves look great"}})
	pool.QueryRow(ctx, "SELECT status FROM improvement_plans WHERE id = $1", planID).Scan(&st)
	if st != "closed" {
		t.Errorf("plan status %q", st)
	}

	// Profile photo.
	if loc := upload(alice, "/performance/staff/"+strconv.Itoa(jane)+"/photo", nil, testPNG()).Header().Get("Location"); !strings.Contains(loc, "msg=photo") {
		t.Errorf("photo upload: %q", loc)
	}
	if loc := upload(alice, "/performance/staff/"+strconv.Itoa(jane)+"/photo", nil, []byte("not a picture")).Header().Get("Location"); !strings.Contains(loc, "err=photo-type") {
		t.Errorf("bad photo: %q", loc)
	}
	if rec := do(alice, http.MethodGet, "/performance/staff/"+strconv.Itoa(jane)+"/photo", nil); rec.Code != http.StatusOK {
		t.Errorf("photo: %d", rec.Code)
	}
	if !strings.Contains(do(alice, http.MethodGet, "/performance?period=all", nil).Body.String(), "/performance/staff/"+strconv.Itoa(jane)+"/photo?v=") {
		t.Error("dashboard should show the photo")
	}
}

// testPNG is a small valid PNG.
func testPNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := 0; x < 4; x++ {
		img.Set(x, x, color.RGBA{200, 0, 0, 255})
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}
