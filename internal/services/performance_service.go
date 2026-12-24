package services

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Performance limits.
const (
	ReviewCommentMax   = 2000
	FeedbackMax        = 2000
	PlanNotesMax       = 2000
	PlanOutcomeMax     = 1000
	ResourceTitleMax   = 200
	ResourceURLMax     = 2000
	StaffPhotoSide     = 480  // pixels on the longest edge
	TrainingPhotoSide  = 1600 // pixels on the longest edge
	scorecardReviews   = 50
	scorecardFeedback  = 30
	scorecardAwaiting  = 20
	dashboardTrendWeek = 12 // weeks shown in weekly trends
	dashboardTrendMon  = 6  // months shown in monthly trends
)

var (
	// ErrNotReviewable means the task can't be rated (yet): it is not
	// done, or not assigned to anyone.
	ErrNotReviewable = errors.New("this task can't be rated")
	// ErrPlanNotFound means the plan is not in the workspace (or, when
	// changing it, is already closed).
	ErrPlanNotFound = errors.New("improvement plan not found")
	// ErrResourceNotFound means there is no such training photo.
	ErrResourceNotFound = errors.New("training material not found")
	// ErrPhotoNotFound means the staff member has no photo.
	ErrPhotoNotFound = errors.New("staff photo not found")
)

// FieldErrors maps form field names to messages for the person filling
// in the form.
type FieldErrors map[string]string

func (e FieldErrors) Error() string { return "the form is not valid" }

// Period is the stretch of days performance is measured over. From and To
// are calendar days (midnight UTC), inclusive; both are nil for all time.
type Period struct {
	Key      string // "day", "week", "month", "all" or "custom"
	From, To *time.Time
	Label    string
}

// PeriodKeys lists the period choices, in the order they are offered.
var PeriodKeys = []string{"day", "week", "month", "all", "custom"}

func (p Period) dates() repository.DateRange {
	return repository.DateRange{From: p.From, To: p.To}
}

// previous is the period of the same length just before p, or false for
// all time.
func (p Period) previous() (Period, bool) {
	if p.From == nil || p.To == nil {
		return Period{}, false
	}
	days := int(p.To.Sub(*p.From).Hours()/24) + 1
	to := p.From.AddDate(0, 0, -1)
	from := to.AddDate(0, 0, -(days - 1))
	return Period{Key: "previous", From: &from, To: &to}, true
}

// PerformanceService measures staff performance from tasks and reviews.
//
// The rules:
//
//   - Averages use only submitted reviews; a finished task nobody has
//     reviewed is not a rated task.
//
//   - Only tasks assigned to a staff member count for them. Cancelled
//     tasks never count for or against anyone.
//
//   - Reviews keep a copy of the person's name and position, so history is
//     unchanged when a profile is edited.
//
//   - Anyone on the team can rate a teammate, never themselves (a staff
//     record with their email): once per finished task, and once a day
//     for their work in general. Every rating counts toward the average.
//
// Who may see what is the caller's job.
type PerformanceService struct {
	repo  repository.PerformanceRepository
	staff repository.StaffRepository
	tasks *TaskService
	loc   *time.Location
	now   func() time.Time
}

func NewPerformanceService(repo repository.PerformanceRepository, staff repository.StaffRepository, tasks *TaskService, loc *time.Location) *PerformanceService {
	if loc == nil {
		loc = time.UTC
	}
	return &PerformanceService{repo: repo, staff: staff, tasks: tasks, loc: loc, now: time.Now}
}

// Today is the current business day as midnight UTC.
func (s *PerformanceService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), s.Location(ctx))
}

func (s *PerformanceService) tz(ctx context.Context) string { return s.Location(ctx).String() }

// Location is the business's own timezone carried by ctx, or the app's when
// it hasn't set one (#1516).
func (s *PerformanceService) Location(ctx context.Context) *time.Location {
	return config.BusinessLocation(ctx, s.loc)
}

// ResolvePeriod turns the period filter into dates. Unknown keys mean
// "month". A custom range needs from and to as YYYY-MM-DD, at most about
// five years apart; problems are returned as FieldErrors.
func (s *PerformanceService) ResolvePeriod(ctx context.Context, key, from, to string) (Period, error) {
	today := s.Today(ctx)
	day := func(t time.Time) *time.Time { return &t }
	switch key {
	case "day":
		return Period{Key: key, From: day(today), To: day(today), Label: "Today · " + today.Format("Jan 2, 2006")}, nil
	case "week":
		start := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
		end := start.AddDate(0, 0, 6)
		return Period{Key: key, From: day(start), To: day(end), Label: "This week · " + rangeLabel(start, end)}, nil
	case "all":
		return Period{Key: key, Label: "All time"}, nil
	case "custom":
		f, err1 := time.Parse("2006-01-02", strings.TrimSpace(from))
		t, err2 := time.Parse("2006-01-02", strings.TrimSpace(to))
		errs := FieldErrors{}
		if err1 != nil || f.Year() < 2000 {
			errs["from"] = "Enter a start date."
		}
		if err2 != nil || t.Year() > 2100 {
			errs["to"] = "Enter an end date."
		}
		if len(errs) == 0 && t.Before(f) {
			errs["to"] = "The end date must be on or after the start date."
		}
		if len(errs) == 0 && t.Sub(f) > 5*366*24*time.Hour {
			errs["to"] = "Choose a range of five years or less."
		}
		if len(errs) > 0 {
			return Period{Key: key}, errs
		}
		return Period{Key: key, From: day(f), To: day(t), Label: rangeLabel(f, t)}, nil
	default:
		start := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 1, -1)
		return Period{Key: "month", From: day(start), To: day(end), Label: "This month · " + today.Format("January 2006")}, nil
	}
}

func rangeLabel(from, to time.Time) string {
	if from.Equal(to) {
		return from.Format("Jan 2, 2006")
	}
	if from.Year() == to.Year() {
		return from.Format("Jan 2") + " – " + to.Format("Jan 2, 2006")
	}
	return from.Format("Jan 2, 2006") + " – " + to.Format("Jan 2, 2006")
}

// StaffPerformance is one staff member's numbers for a period.
type StaffPerformance struct {
	Staff   domain.Staff
	Name    string
	Tasks   domain.StaffTaskCounts
	Ratings domain.StaffRatingStats
	// Previous is the average rating in the period before (nil when there
	// were no reviews then, or the period is all time).
	Previous  *float64
	OpenPlans int
	// PhotoAt is when the profile photo was saved (nil without one).
	PhotoAt *time.Time
	// Rank is the leaderboard position among rated staff (0 if unrated).
	Rank int
	// Reasons say why the person needs support (empty when they don't).
	Reasons []string
}

// Rated reports whether any review counts in the period.
func (p StaffPerformance) Rated() bool { return p.Ratings.Reviews > 0 }

// Change is the rating now minus the rating in the previous period.
func (p StaffPerformance) Change() (float64, bool) {
	if !p.Rated() || p.Previous == nil {
		return 0, false
	}
	return p.Ratings.Overall - *p.Previous, true
}

// PerformanceDashboard is the overview for managers.
type PerformanceDashboard struct {
	Period Period
	Role   string   // job position filter ("" for everyone)
	Roles  []string // positions to choose from

	ActiveStaff int
	Totals      domain.StaffTaskCounts
	// Average is the mean of every review in the period.
	Average float64
	Reviews int

	// Leaderboard ranks active staff: rated people by average rating,
	// then completion rate and number of reviews; unrated people after.
	Leaderboard      []StaffPerformance
	Top              []StaffPerformance
	NeedsImprovement []StaffPerformance
	Improvers        []StaffPerformance
	Decliners        []StaffPerformance

	AwaitingReview int
	Weekly         []domain.TrendPoint
	Monthly        []domain.TrendPoint
}

// fullName joins a staff member's names.
func fullName(s domain.Staff) string {
	return strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " ")
}

func activeStaff(s domain.Staff) bool { return s.Status == "" || s.Status == "active" }

// Dashboard builds the overview for a period and job position.
func (s *PerformanceService) Dashboard(ctx context.Context, workspaceID int, p Period, role string) (PerformanceDashboard, error) {
	if workspaceID <= 0 {
		return PerformanceDashboard{}, ErrNoWorkspace
	}
	d := PerformanceDashboard{Period: p, Role: strings.TrimSpace(role)}

	staff, err := s.staff.List(ctx, workspaceID)
	if err != nil {
		return d, err
	}
	roles := map[string]bool{}
	for _, st := range staff {
		if activeStaff(st) && st.Role != "" {
			roles[st.Role] = true
		}
	}
	for r := range roles {
		d.Roles = append(d.Roles, r)
	}
	sort.Strings(d.Roles)
	if d.Role != "" && !roles[d.Role] {
		d.Role = ""
	}

	people, err := s.measure(ctx, workspaceID, p, staff, func(st domain.Staff) bool {
		return activeStaff(st) && (d.Role == "" || st.Role == d.Role)
	})
	if err != nil {
		return d, err
	}
	d.ActiveStaff = len(people)

	weighted := 0.0
	for _, sp := range people {
		d.Totals.Assigned += sp.Tasks.Assigned
		d.Totals.Completed += sp.Tasks.Completed
		d.Totals.Pending += sp.Tasks.Pending
		d.Totals.Overdue += sp.Tasks.Overdue
		d.Totals.Cancelled += sp.Tasks.Cancelled
		d.Totals.WithDue += sp.Tasks.WithDue
		d.Totals.OnTime += sp.Tasks.OnTime
		d.Reviews += sp.Ratings.Reviews
		weighted += sp.Ratings.Overall * float64(sp.Ratings.Reviews)
	}
	if d.Reviews > 0 {
		d.Average = weighted / float64(d.Reviews)
	}

	rankPeople(people)
	d.Leaderboard = people
	for _, sp := range people {
		if sp.Rated() && sp.Ratings.Overall >= domain.TopRating && len(d.Top) < 3 {
			d.Top = append(d.Top, sp)
		}
		if len(sp.Reasons) > 0 {
			d.NeedsImprovement = append(d.NeedsImprovement, sp)
		}
		if c, ok := sp.Change(); ok && c >= 0.25 {
			d.Improvers = append(d.Improvers, sp)
		} else if ok && c <= -0.25 {
			d.Decliners = append(d.Decliners, sp)
		}
	}
	sort.SliceStable(d.Improvers, func(i, j int) bool {
		a, _ := d.Improvers[i].Change()
		b, _ := d.Improvers[j].Change()
		return a > b
	})
	sort.SliceStable(d.Decliners, func(i, j int) bool {
		a, _ := d.Decliners[i].Change()
		b, _ := d.Decliners[j].Change()
		return a < b
	})
	sort.SliceStable(d.NeedsImprovement, func(i, j int) bool {
		a, b := d.NeedsImprovement[i], d.NeedsImprovement[j]
		if a.Rated() != b.Rated() {
			return a.Rated()
		}
		return a.Ratings.Overall < b.Ratings.Overall
	})

	if d.AwaitingReview, err = s.repo.AwaitingReview(ctx, workspaceID); err != nil {
		return d, err
	}
	today := s.Today(ctx)
	if d.Weekly, err = s.repo.Trend(ctx, workspaceID, "week", today.AddDate(0, 0, -7*(dashboardTrendWeek-1)), today, s.tz(ctx), 0, d.Role); err != nil {
		return d, err
	}
	if d.Monthly, err = s.repo.Trend(ctx, workspaceID, "month", today.AddDate(0, -(dashboardTrendMon-1), 0), today, s.tz(ctx), 0, d.Role); err != nil {
		return d, err
	}
	return d, nil
}

// measure gathers the period's numbers for the staff that keep allows.
func (s *PerformanceService) measure(ctx context.Context, workspaceID int, p Period, staff []domain.Staff, keep func(domain.Staff) bool) ([]StaffPerformance, error) {
	counts, err := s.repo.TaskCounts(ctx, workspaceID, p.dates(), s.Today(ctx), s.tz(ctx), 0)
	if err != nil {
		return nil, err
	}
	ratings, err := s.repo.RatingStats(ctx, workspaceID, p.dates(), s.tz(ctx), 0)
	if err != nil {
		return nil, err
	}
	var before []domain.StaffRatingStats
	if prev, ok := p.previous(); ok {
		if before, err = s.repo.RatingStats(ctx, workspaceID, prev.dates(), s.tz(ctx), 0); err != nil {
			return nil, err
		}
	}
	plans, err := s.repo.OpenPlans(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	photos, err := s.repo.PhotoVersions(ctx, workspaceID)
	if err != nil {
		return nil, err
	}

	byID := map[int]*StaffPerformance{}
	var out []StaffPerformance
	for _, st := range staff {
		if keep(st) {
			out = append(out, StaffPerformance{Staff: st, Name: fullName(st), OpenPlans: plans[st.ID]})
		}
	}
	for i := range out {
		sp := &out[i]
		byID[sp.Staff.ID] = sp
		if at, ok := photos[sp.Staff.ID]; ok {
			sp.PhotoAt = &at
		}
	}
	for _, c := range counts {
		if sp := byID[c.StaffID]; sp != nil {
			sp.Tasks = c
		}
	}
	for _, r := range ratings {
		if sp := byID[r.StaffID]; sp != nil {
			sp.Ratings = r
		}
	}
	for _, r := range before {
		if sp := byID[r.StaffID]; sp != nil && r.Reviews > 0 {
			v := r.Overall
			sp.Previous = &v
		}
	}
	for i := range out {
		sp := &out[i]
		if sp.Rated() && sp.Ratings.Overall < domain.LowRating {
			sp.Reasons = append(sp.Reasons, fmt.Sprintf("Average rating %.1f, below %.1f", sp.Ratings.Overall, domain.LowRating))
		}
		if c, ok := sp.Change(); ok && c <= -1 {
			sp.Reasons = append(sp.Reasons, fmt.Sprintf("Rating fell %.1f from the previous period", -c))
		}
		if sp.OpenPlans > 0 {
			sp.Reasons = append(sp.Reasons, "On an improvement plan")
		}
	}
	return out, nil
}

// rankPeople sorts the leaderboard and numbers the rated people.
func rankPeople(people []StaffPerformance) {
	sort.SliceStable(people, func(i, j int) bool {
		a, b := people[i], people[j]
		if a.Rated() != b.Rated() {
			return a.Rated()
		}
		if a.Ratings.Overall != b.Ratings.Overall {
			return a.Ratings.Overall > b.Ratings.Overall
		}
		if ca, cb := a.Tasks.CompletionPercent(), b.Tasks.CompletionPercent(); ca != cb {
			return ca > cb
		}
		if a.Ratings.Reviews != b.Ratings.Reviews {
			return a.Ratings.Reviews > b.Ratings.Reviews
		}
		return a.Name < b.Name
	})
	rank := 0
	for i := range people {
		if !people[i].Rated() {
			break
		}
		// People with the same rating and completion share a rank.
		if i == 0 || people[i].Ratings.Overall != people[i-1].Ratings.Overall ||
			people[i].Tasks.CompletionPercent() != people[i-1].Tasks.CompletionPercent() {
			rank = i + 1
		}
		people[i].Rank = rank
	}
}

// Scorecard is one staff member's performance profile.
type Scorecard struct {
	StaffPerformance
	Period     Period
	Weekly     []domain.TrendPoint
	Monthly    []domain.TrendPoint
	Reviews    []domain.TaskReview
	Awaiting   []domain.Task
	Feedback   []domain.StaffFeedback
	Plans      []domain.ImprovementPlan
	ReviewsAll int // reviews ever, for "showing the latest N"
}

// Scorecard builds a staff member's profile for a period. Inactive staff
// have scorecards too, so their history stays available.
func (s *PerformanceService) Scorecard(ctx context.Context, workspaceID, staffID int, p Period) (Scorecard, error) {
	if workspaceID <= 0 {
		return Scorecard{}, ErrNoWorkspace
	}
	st, err := s.findStaff(ctx, workspaceID, staffID)
	if err != nil {
		return Scorecard{}, err
	}
	people, err := s.measure(ctx, workspaceID, p, []domain.Staff{st}, func(domain.Staff) bool { return true })
	if err != nil {
		return Scorecard{}, err
	}
	sc := Scorecard{StaffPerformance: people[0], Period: p}
	today := s.Today(ctx)
	if sc.Weekly, err = s.repo.Trend(ctx, workspaceID, "week", today.AddDate(0, 0, -7*(dashboardTrendWeek-1)), today, s.tz(ctx), staffID, ""); err != nil {
		return sc, err
	}
	if sc.Monthly, err = s.repo.Trend(ctx, workspaceID, "month", today.AddDate(0, -(dashboardTrendMon-1), 0), today, s.tz(ctx), staffID, ""); err != nil {
		return sc, err
	}
	if sc.Reviews, err = s.repo.Reviews(ctx, workspaceID, staffID, scorecardReviews); err != nil {
		return sc, err
	}
	if sc.Awaiting, err = s.repo.Unreviewed(ctx, workspaceID, staffID, scorecardAwaiting); err != nil {
		return sc, err
	}
	if sc.Feedback, err = s.repo.Feedback(ctx, workspaceID, staffID, scorecardFeedback); err != nil {
		return sc, err
	}
	if sc.Plans, err = s.repo.Plans(ctx, workspaceID, staffID, 0); err != nil {
		return sc, err
	}
	return sc, nil
}

func (s *PerformanceService) findStaff(ctx context.Context, workspaceID, staffID int) (domain.Staff, error) {
	if staffID <= 0 {
		return domain.Staff{}, ErrStaffNotFound
	}
	staff, err := s.staff.List(ctx, workspaceID)
	if err != nil {
		return domain.Staff{}, err
	}
	for _, st := range staff {
		if st.ID == staffID {
			return st, nil
		}
	}
	return domain.Staff{}, ErrStaffNotFound
}

// ErrSelfReview is returned when someone tries to rate their own work.
var ErrSelfReview = errors.New("you can't rate your own work")

// Rater is who is rating: the signed-in user, and whether they are an
// owner or admin.
type Rater struct {
	User    domain.User
	Manager bool
}

// isStaffOf reports whether st is u's own record: the one linked to their
// login, or one with their email. A staff record may have no email, so the
// link alone must be enough.
func isStaffOf(st domain.Staff, u domain.User) bool {
	if u.ID != 0 && st.UserID == u.ID {
		return true
	}
	email := strings.TrimSpace(u.Email)
	return email != "" && strings.EqualFold(strings.TrimSpace(st.Email), email)
}

// MyStaff returns the staff records that are the signed-in user. Nobody
// may rate their own, and the user sees their scorecards.
func (s *PerformanceService) MyStaff(ctx context.Context, workspaceID int, u domain.User) ([]domain.Staff, error) {
	staff, err := s.staff.List(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var mine []domain.Staff
	for _, st := range staff {
		if isStaffOf(st, u) {
			mine = append(mine, st)
		}
	}
	return mine, nil
}

// IsMe reports whether staffID is one of the user's own staff records.
func (s *PerformanceService) IsMe(ctx context.Context, workspaceID int, u domain.User, staffID int) (bool, error) {
	mine, err := s.MyStaff(ctx, workspaceID, u)
	if err != nil {
		return false, err
	}
	for _, st := range mine {
		if st.ID == staffID {
			return true, nil
		}
	}
	return false, nil
}

// ReviewTarget returns a task to rate and the rater's own rating of it
// (nil if they haven't rated it). ErrTaskNotFound if it is not in the
// workspace; ErrNotReviewable unless it is done and assigned;
// ErrSelfReview if it is the rater's own task.
func (s *PerformanceService) ReviewTarget(ctx context.Context, workspaceID, taskID int, rater domain.User) (domain.Task, *domain.TaskReview, error) {
	t, err := s.tasks.GetTask(ctx, workspaceID, taskID)
	if err != nil {
		return domain.Task{}, nil, err
	}
	var existing *domain.TaskReview
	rv, err := s.repo.ReviewForTask(ctx, workspaceID, taskID, rater.ID)
	switch {
	case err == nil:
		existing = &rv
	case !errors.Is(err, repository.ErrNotFound):
		return t, nil, err
	}
	if t.StaffID == 0 || t.Status != domain.TaskDone {
		return t, existing, ErrNotReviewable
	}
	me, err := s.IsMe(ctx, workspaceID, rater, t.StaffID)
	if err != nil {
		return t, existing, err
	}
	if me {
		return t, existing, ErrSelfReview
	}
	return t, existing, nil
}

// ReviewInput is a submitted review form.
type ReviewInput struct {
	// Ratings by category key, 1-5; 0 for an optional category means
	// "not applicable".
	Ratings map[string]int
	Comment string
}

// check validates a rating form into a review (without its target).
func (in ReviewInput) check(rater Rater) (domain.TaskReview, error) {
	errs := FieldErrors{}
	for _, c := range domain.RatingCategories {
		v := in.Ratings[c.Key]
		if v == 0 && c.Optional {
			continue
		}
		if v < 1 || v > 5 {
			errs[c.Key] = "Choose 1 to 5 stars."
		}
	}
	comment := strings.TrimSpace(in.Comment)
	if utf8.RuneCountInString(comment) > ReviewCommentMax {
		errs["comment"] = fmt.Sprintf("Keep the comment under %d characters.", ReviewCommentMax)
	}
	if len(errs) > 0 {
		return domain.TaskReview{}, errs
	}
	rv := domain.TaskReview{
		Completion:   in.Ratings[domain.CategoryCompletion],
		Quality:      in.Ratings[domain.CategoryQuality],
		Timeliness:   in.Ratings[domain.CategoryTimeliness],
		Consistency:  in.Ratings[domain.CategoryConsistency],
		Training:     in.Ratings[domain.CategoryTraining],
		Comment:      comment,
		ReviewerID:   rater.User.ID,
		ReviewerName: personName(rater.User),
		ByManager:    rater.Manager,
	}
	rv.Overall = domain.OverallRating(rv.Completion, rv.Quality, rv.Timeliness, rv.Consistency, rv.Training)
	return rv, nil
}

// SubmitReview saves the rater's rating of a finished task, replacing
// their earlier rating of it. Each person rates a task once; everyone's
// ratings count. Form problems come back as FieldErrors.
func (s *PerformanceService) SubmitReview(ctx context.Context, workspaceID int, rater Rater, taskID int, in ReviewInput) (domain.TaskReview, error) {
	if _, _, err := s.ReviewTarget(ctx, workspaceID, taskID, rater.User); err != nil {
		return domain.TaskReview{}, err
	}
	rv, err := in.check(rater)
	if err != nil {
		return domain.TaskReview{}, err
	}
	rv.WorkspaceID, rv.TaskID, rv.Kind = workspaceID, taskID, domain.ReviewKindTask
	saved, err := s.repo.SaveReview(ctx, rv, s.tz(ctx))
	if errors.Is(err, repository.ErrNotFound) {
		// The task changed between the check and the save.
		return domain.TaskReview{}, ErrNotReviewable
	}
	return saved, err
}

// TeammateTarget returns a staff member to rate and the rater's rating of
// them today (nil if none). ErrStaffNotFound if they aren't in the
// workspace; ErrNotReviewable if they're inactive; ErrSelfReview if it's
// the rater.
func (s *PerformanceService) TeammateTarget(ctx context.Context, workspaceID int, rater domain.User, staffID int) (domain.Staff, *domain.TaskReview, error) {
	st, err := s.findStaff(ctx, workspaceID, staffID)
	if err != nil {
		return domain.Staff{}, nil, err
	}
	var existing *domain.TaskReview
	rv, err := s.repo.TeammateRating(ctx, workspaceID, staffID, rater.ID, s.Today(ctx))
	switch {
	case err == nil:
		existing = &rv
	case !errors.Is(err, repository.ErrNotFound):
		return st, nil, err
	}
	me, err := s.IsMe(ctx, workspaceID, rater, staffID)
	if err != nil {
		return st, existing, err
	}
	switch {
	case me:
		return st, existing, ErrSelfReview
	case st.Status != "" && st.Status != StaffActive:
		return st, existing, ErrNotReviewable
	}
	return st, existing, nil
}

// RateTeammate saves the rater's rating of a teammate's work in general.
// One a day per teammate: rating again the same day replaces it.
func (s *PerformanceService) RateTeammate(ctx context.Context, workspaceID int, rater Rater, staffID int, in ReviewInput) (domain.TaskReview, error) {
	if _, _, err := s.TeammateTarget(ctx, workspaceID, rater.User, staffID); err != nil {
		return domain.TaskReview{}, err
	}
	rv, err := in.check(rater)
	if err != nil {
		return domain.TaskReview{}, err
	}
	rv.WorkspaceID, rv.StaffID, rv.Kind = workspaceID, staffID, domain.ReviewKindTeammate
	saved, err := s.repo.SaveTeammateRating(ctx, rv, s.Today(ctx))
	if errors.Is(err, repository.ErrNotFound) {
		return domain.TaskReview{}, ErrStaffNotFound
	}
	return saved, err
}

// RateableDays is how far back the "rate your team" list looks for
// finished tasks.
const RateableDays = 14

// TeamToRate is what a team member can rate right now.
type TeamToRate struct {
	// Mine are the user's own staff records (usually zero or one).
	Mine []domain.Staff
	// Teammates are the other active staff, by name.
	Teammates []domain.Staff
	// Tasks are teammates' tasks finished in the last RateableDays days
	// that the user hasn't rated, newest first.
	Tasks []domain.Task
}

// TeamToRate lists the teammates and finished tasks u can rate.
func (s *PerformanceService) TeamToRate(ctx context.Context, workspaceID int, u domain.User) (TeamToRate, error) {
	var out TeamToRate
	staff, err := s.staff.List(ctx, workspaceID)
	if err != nil {
		return out, err
	}
	var skip []int
	for _, st := range staff {
		switch {
		case isStaffOf(st, u):
			out.Mine = append(out.Mine, st)
			skip = append(skip, st.ID)
		case st.Status == "" || st.Status == StaffActive:
			out.Teammates = append(out.Teammates, st)
		}
	}
	sort.SliceStable(out.Teammates, func(i, j int) bool {
		return strings.ToLower(fullName(out.Teammates[i])) < strings.ToLower(fullName(out.Teammates[j]))
	})
	since := s.Today(ctx).AddDate(0, 0, -RateableDays)
	out.Tasks, err = s.repo.RateableTasks(ctx, workspaceID, u.ID, skip, since, 30)
	return out, err
}

func personName(u domain.User) string {
	if n := strings.TrimSpace(u.FullName); n != "" {
		return n
	}
	return u.Email
}

func cleanText(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }

// AddFeedback saves a manager's comment on a staff member.
func (s *PerformanceService) AddFeedback(ctx context.Context, workspaceID int, author domain.User, staffID int, body string) (domain.StaffFeedback, error) {
	body = cleanText(body)
	switch {
	case body == "":
		return domain.StaffFeedback{}, FieldErrors{"feedback": "Write your feedback."}
	case utf8.RuneCountInString(body) > FeedbackMax:
		return domain.StaffFeedback{}, FieldErrors{"feedback": fmt.Sprintf("Keep feedback under %d characters.", FeedbackMax)}
	}
	f, err := s.repo.AddFeedback(ctx, workspaceID, author.ID, domain.StaffFeedback{
		StaffID: staffID, AuthorName: personName(author), Body: body,
	})
	if errors.Is(err, repository.ErrNotFound) {
		return domain.StaffFeedback{}, ErrStaffNotFound
	}
	return f, err
}

// CreatePlan opens an improvement plan for a staff member.
func (s *PerformanceService) CreatePlan(ctx context.Context, workspaceID int, author domain.User, staffID int, notes string) (domain.ImprovementPlan, error) {
	notes = cleanText(notes)
	switch {
	case notes == "":
		return domain.ImprovementPlan{}, FieldErrors{"notes": "Describe what needs to improve."}
	case utf8.RuneCountInString(notes) > PlanNotesMax:
		return domain.ImprovementPlan{}, FieldErrors{"notes": fmt.Sprintf("Keep notes under %d characters.", PlanNotesMax)}
	}
	p, err := s.repo.CreatePlan(ctx, workspaceID, author.ID, domain.ImprovementPlan{
		StaffID: staffID, Notes: notes, CreatedByName: personName(author),
	})
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ImprovementPlan{}, ErrStaffNotFound
	}
	return p, err
}

// Plan returns one improvement plan with its training and materials.
func (s *PerformanceService) Plan(ctx context.Context, workspaceID, planID int) (domain.ImprovementPlan, error) {
	if workspaceID <= 0 || planID <= 0 {
		return domain.ImprovementPlan{}, ErrPlanNotFound
	}
	plans, err := s.repo.Plans(ctx, workspaceID, 0, planID)
	if err != nil {
		return domain.ImprovementPlan{}, err
	}
	if len(plans) == 0 {
		return domain.ImprovementPlan{}, ErrPlanNotFound
	}
	return plans[0], nil
}

// AddTraining assigns a training task to the plan's staff member.
func (s *PerformanceService) AddTraining(ctx context.Context, workspaceID int, author domain.User, planID int, title, notes string, due *time.Time) (domain.Task, error) {
	p, err := s.Plan(ctx, workspaceID, planID)
	if err != nil {
		return domain.Task{}, err
	}
	if p.Status != domain.PlanOpen {
		return domain.Task{}, ErrPlanNotFound
	}
	t, err := s.tasks.CreateTask(ctx, domain.Task{
		WorkspaceID: workspaceID, StaffID: p.StaffID, Title: title, Notes: notes,
		Priority: "high", DueDate: due, Kind: domain.TaskKindTraining, PlanID: p.ID,
		CreatedBy: author.ID,
	})
	var te TaskErrors
	if errors.As(err, &te) {
		fe := FieldErrors{}
		for k, v := range te {
			fe["training_"+k] = v
		}
		return domain.Task{}, fe
	}
	return t, err
}

// ResourceKinds lists the kinds of training material.
var ResourceKinds = []string{domain.ResourceVideo, domain.ResourcePhoto, domain.ResourceLink}

// AddResource attaches training material to a plan: a video or link (an
// http or https address) or an uploaded photo.
func (s *PerformanceService) AddResource(ctx context.Context, workspaceID, planID int, kind, title, link string, photo []byte) (domain.PlanResource, error) {
	errs := FieldErrors{}
	title = strings.Join(strings.Fields(title), " ")
	link = strings.TrimSpace(link)
	switch {
	case title == "":
		errs["resource_title"] = "Give the material a title."
	case utf8.RuneCountInString(title) > ResourceTitleMax:
		errs["resource_title"] = fmt.Sprintf("Keep the title under %d characters.", ResourceTitleMax)
	}
	if !slices.Contains(ResourceKinds, kind) {
		errs["resource_kind"] = "Choose a video, photo or link."
	}
	var image []byte
	switch {
	case kind == domain.ResourcePhoto && len(photo) > 0:
		if _, err := CheckProductImage(photo); err != nil {
			errs["resource_file"] = err.Error()
		} else if image, err = shrinkJPEG(photo, TrainingPhotoSide); err != nil {
			errs["resource_file"] = "This picture could not be read. Try saving it again as a JPEG or PNG."
		}
	case link == "":
		if kind == domain.ResourcePhoto {
			errs["resource_file"] = "Choose a photo, or paste a link to one."
		} else {
			errs["resource_url"] = "Paste the address of the video or page."
		}
	default:
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(link) > ResourceURLMax {
			errs["resource_url"] = "Enter a full web address starting with https://"
		}
	}
	if len(errs) > 0 {
		return domain.PlanResource{}, errs
	}
	p, err := s.Plan(ctx, workspaceID, planID)
	if err != nil {
		return domain.PlanResource{}, err
	}
	if image != nil {
		link = ""
	}
	res, err := s.repo.AddResource(ctx, workspaceID, domain.PlanResource{
		PlanID: p.ID, Kind: kind, Title: title, URL: link,
	}, image)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.PlanResource{}, ErrPlanNotFound
	}
	return res, err
}

// ResourceImage returns an uploaded training photo (a JPEG).
func (s *PerformanceService) ResourceImage(ctx context.Context, workspaceID, id int) ([]byte, time.Time, error) {
	if workspaceID <= 0 || id <= 0 {
		return nil, time.Time{}, ErrResourceNotFound
	}
	data, at, err := s.repo.ResourceImage(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, time.Time{}, ErrResourceNotFound
	}
	return data, at, err
}

// ClosePlan closes an open plan with a note on how it went.
func (s *PerformanceService) ClosePlan(ctx context.Context, workspaceID, planID int, outcome string) (domain.ImprovementPlan, error) {
	outcome = cleanText(outcome)
	if utf8.RuneCountInString(outcome) > PlanOutcomeMax {
		return domain.ImprovementPlan{}, FieldErrors{"outcome": fmt.Sprintf("Keep the outcome under %d characters.", PlanOutcomeMax)}
	}
	p, err := s.Plan(ctx, workspaceID, planID)
	if err != nil {
		return domain.ImprovementPlan{}, err
	}
	err = s.repo.ClosePlan(ctx, workspaceID, planID, outcome, s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ImprovementPlan{}, ErrPlanNotFound
	}
	return p, err
}

// SetPhoto saves a staff member's profile photo, resized to a small JPEG.
func (s *PerformanceService) SetPhoto(ctx context.Context, workspaceID, staffID int, data []byte) error {
	if workspaceID <= 0 || staffID <= 0 {
		return ErrStaffNotFound
	}
	if _, err := CheckProductImage(data); err != nil {
		return err
	}
	small, err := shrinkJPEG(data, StaffPhotoSide)
	if err != nil {
		return &ImageError{"This picture could not be read. Try saving it again as a JPEG or PNG."}
	}
	if _, err := s.repo.SetPhoto(ctx, workspaceID, staffID, small); errors.Is(err, repository.ErrNotFound) {
		return ErrStaffNotFound
	} else if err != nil {
		return err
	}
	return nil
}

// Photo returns a staff member's profile photo (a JPEG).
func (s *PerformanceService) Photo(ctx context.Context, workspaceID, staffID int) ([]byte, time.Time, error) {
	if workspaceID <= 0 || staffID <= 0 {
		return nil, time.Time{}, ErrPhotoNotFound
	}
	data, at, err := s.repo.Photo(ctx, workspaceID, staffID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, time.Time{}, ErrPhotoNotFound
	}
	return data, at, err
}
