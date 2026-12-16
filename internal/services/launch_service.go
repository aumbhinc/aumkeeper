package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Launch guide limits and errors.
const (
	LaunchOutcomeMax = 2000
	LaunchNoteMax    = 1000
)

var (
	// ErrLaunchBlocked means an earlier day is not done yet.
	ErrLaunchBlocked = errors.New("finish the earlier days first")
	// ErrLaunchClosed means the guide's weekly review is already recorded.
	ErrLaunchClosed = errors.New("this launch week is already reviewed")
	// ErrLaunchCancelled means the day's task was cancelled on the board.
	ErrLaunchCancelled = errors.New("this day was cancelled on the board")
	// ErrLaunchSubmitted means the day's task is waiting for a manager's check.
	ErrLaunchSubmitted = errors.New("this day is waiting for a manager to approve it")
)

// Day states on the launch page.
const (
	LaunchDayDone    = "done"
	LaunchDayNext    = "next"    // the first day not done
	LaunchDayBlocked = "blocked" // waits for an earlier day
	LaunchDayMissing = "missing" // its task was deleted from the board
	// LaunchDayCancelled: the task was cancelled on the board. It can be
	// restored; until then it holds later days up.
	LaunchDayCancelled = "cancelled"
	// LaunchDaySubmitted: the task needs a manager's check before it is done.
	LaunchDaySubmitted = "submitted"
)

// LaunchDayView is one day of the guide, with where it stands.
type LaunchDayView struct {
	Info domain.LaunchStepInfo
	Step domain.LaunchStep
	// Due is the day's due date (midnight UTC carrying a local date).
	Due   time.Time
	State string
	// Late means the day is not done and its date has passed. IsToday
	// marks the day due today.
	Late, IsToday bool
	// BlockedBy is the earlier day that is holding this one up.
	BlockedBy int
}

// LaunchPlanView is the whole guide for one request.
type LaunchPlanView struct {
	Started bool
	Guide   domain.LaunchGuide
	Days    []LaunchDayView
	// Today is the business date in the workspace time zone.
	Today time.Time
	Done  int
	// Next is the first day not done (0 when all seven are done).
	Next int
	// Late counts days not done whose date has passed; Missing counts days
	// whose task was deleted.
	Late, Missing int
	// ReviewReady means all seven days are done and no decision is
	// recorded yet.
	ReviewReady bool
}

// BuildLaunchView works out each day's state from the guide, its steps and
// today's business date. Days run in order: a day is blocked while any
// earlier day is not done, so reopening an earlier day moves "next" back to
// it without changing any task.
func BuildLaunchView(g domain.LaunchGuide, steps []domain.LaunchStep, today time.Time) LaunchPlanView {
	v := LaunchPlanView{Started: true, Guide: g, Today: today}
	byDay := map[int]domain.LaunchStep{}
	for _, s := range steps {
		byDay[s.Day] = s
	}
	for _, info := range domain.LaunchSteps {
		d := LaunchDayView{Info: info, Due: domain.LaunchDueDate(g.StartDate, info.Day)}
		s, ok := byDay[info.Day]
		d.Step = s
		if ok && s.Due != nil {
			d.Due = *s.Due
		}
		switch {
		case ok && s.Done():
			d.State = LaunchDayDone
			v.Done++
		case v.Next != 0:
			d.State, d.BlockedBy = LaunchDayBlocked, v.Next
		case !ok:
			d.State = LaunchDayMissing
			v.Next = info.Day
		case s.Status == domain.TaskCancelled:
			d.State = LaunchDayCancelled
			v.Next = info.Day
		case s.Status == domain.TaskSubmitted:
			d.State = LaunchDaySubmitted
			v.Next = info.Day
		default:
			d.State = LaunchDayNext
			v.Next = info.Day
		}
		if !ok {
			v.Missing++
		}
		if d.State != LaunchDayDone {
			d.Late = d.Due.Before(today)
			if d.Late {
				v.Late++
			}
		}
		d.IsToday = d.Due.Equal(today)
		v.Days = append(v.Days, d)
	}
	v.ReviewReady = v.Done == domain.LaunchDays && !g.Reviewed()
	return v
}

// LaunchTaskActions moves a day's task; *TaskService satisfies it.
type LaunchTaskActions interface {
	ApplyAction(ctx context.Context, workspaceID, id int, action string) error
}

// LaunchService runs the seven-day launch guide (#387). Days are tasks on
// the existing board. Nothing here contacts anyone: the guide only plans
// and records, and the member sends any outreach themselves.
type LaunchService struct {
	repo  repository.LaunchRepository
	tasks LaunchTaskActions
	now   func() time.Time
	loc   *time.Location
}

func NewLaunchService(repo repository.LaunchRepository, tasks LaunchTaskActions, loc *time.Location) *LaunchService {
	return &LaunchService{repo: repo, tasks: tasks, now: time.Now, loc: loc}
}

func (s *LaunchService) today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// Overview returns the newest guide; Started is false when there is none.
func (s *LaunchService) Overview(ctx context.Context, workspaceID int) (LaunchPlanView, error) {
	if workspaceID <= 0 {
		return LaunchPlanView{}, ErrNoWorkspace
	}
	g, steps, err := s.repo.Latest(ctx, workspaceID)
	if errors.Is(err, repository.ErrNotFound) {
		return LaunchPlanView{Today: s.today(ctx)}, nil
	}
	if err != nil {
		return LaunchPlanView{}, err
	}
	return BuildLaunchView(g, steps, s.today(ctx)), nil
}

// Start makes the seven dated tasks, beginning today, after an explicit
// start by an owner or admin. Starting again keeps what exists, with its
// dates, status and notes, and only restores days whose task was deleted.
func (s *LaunchService) Start(ctx context.Context, workspaceID, userID int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	seeds := make([]repository.LaunchSeed, 0, domain.LaunchDays)
	for _, info := range domain.LaunchSteps {
		seeds = append(seeds, repository.LaunchSeed{
			Day:   info.Day,
			Title: fmt.Sprintf("Launch day %d: %s", info.Day, info.Title),
		})
	}
	_, err := s.repo.Start(ctx, workspaceID, userID, s.today(ctx), seeds)
	return err
}

// open loads the newest guide, which must exist and not be reviewed.
func (s *LaunchService) open(ctx context.Context, workspaceID int) (LaunchPlanView, error) {
	if workspaceID <= 0 {
		return LaunchPlanView{}, ErrNoWorkspace
	}
	g, steps, err := s.repo.Latest(ctx, workspaceID)
	if err != nil {
		return LaunchPlanView{}, err
	}
	if g.Reviewed() {
		return LaunchPlanView{}, ErrLaunchClosed
	}
	return BuildLaunchView(g, steps, s.today(ctx)), nil
}

func validDay(day int) bool { return day >= 1 && day <= domain.LaunchDays }

// SaveNotes saves the member's notes for a day on its task.
func (s *LaunchService) SaveNotes(ctx context.Context, workspaceID, day int, notes string) error {
	if !validDay(day) {
		return repository.ErrNotFound
	}
	notes = strings.TrimSpace(notes)
	if utf8.RuneCountInString(notes) > TaskNotesMax {
		return ErrInvalidInput
	}
	v, err := s.open(ctx, workspaceID)
	if err != nil {
		return err
	}
	return s.repo.SetNotes(ctx, workspaceID, v.Guide.ID, day, notes)
}

// Finish marks a day done. It refuses a day that waits for an earlier one.
func (s *LaunchService) Finish(ctx context.Context, workspaceID, day int) error {
	if !validDay(day) {
		return repository.ErrNotFound
	}
	v, err := s.open(ctx, workspaceID)
	if err != nil {
		return err
	}
	d := v.Days[day-1]
	switch d.State {
	case LaunchDayMissing:
		return repository.ErrNotFound
	case LaunchDayBlocked:
		return ErrLaunchBlocked
	case LaunchDayCancelled:
		return ErrLaunchCancelled
	case LaunchDaySubmitted:
		return ErrLaunchSubmitted
	case LaunchDayDone:
		return nil // a retry changes nothing
	}
	if err := translateTaskErr(s.tasks.ApplyAction(ctx, workspaceID, d.Step.TaskID, TaskActionDone)); err != nil {
		return err
	}
	// A task that needs checking becomes "submitted", not done. Say so
	// instead of reporting a day as done that still holds up the week.
	if _, steps, err := s.repo.Latest(ctx, workspaceID); err == nil {
		for _, st := range steps {
			if st.Day == day && st.Status == domain.TaskSubmitted {
				return ErrLaunchSubmitted
			}
		}
	}
	return nil
}

// Reopen takes a day back to "to do". Later days then wait for it again.
func (s *LaunchService) Reopen(ctx context.Context, workspaceID, day int) error {
	if !validDay(day) {
		return repository.ErrNotFound
	}
	v, err := s.open(ctx, workspaceID)
	if err != nil {
		return err
	}
	d := v.Days[day-1]
	if d.State == LaunchDayMissing {
		return repository.ErrNotFound
	}
	if d.State == LaunchDaySubmitted {
		return ErrLaunchSubmitted // a manager decides; not "closed"
	}
	return translateTaskErr(s.tasks.ApplyAction(ctx, workspaceID, d.Step.TaskID, TaskActionReopen))
}

// Resume moves the days not yet done to today and the days after it, in
// order. It re-dates existing tasks and never makes new ones, so resuming
// twice is the same as once. It says how many days moved.
func (s *LaunchService) Resume(ctx context.Context, workspaceID int) (int, error) {
	v, err := s.open(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	if v.Late == 0 {
		return 0, nil
	}
	return s.repo.Reschedule(ctx, workspaceID, v.Guide.ID, v.Today)
}

// Review records the outcome and a continue, change or stop decision once,
// after day seven. Continue and change make one follow-up task a week out;
// stop makes none.
func (s *LaunchService) Review(ctx context.Context, workspaceID, userID int, outcome, decision, note string) error {
	outcome = strings.TrimSpace(outcome)
	note = strings.TrimSpace(note)
	if !domain.ValidLaunchDecision(decision) || outcome == "" ||
		utf8.RuneCountInString(outcome) > LaunchOutcomeMax || utf8.RuneCountInString(note) > LaunchNoteMax {
		return ErrInvalidInput
	}
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	g, steps, err := s.repo.Latest(ctx, workspaceID)
	if err != nil {
		return err
	}
	if g.Reviewed() {
		return repository.ErrLaunchReviewed
	}
	today := s.today(ctx)
	if v := BuildLaunchView(g, steps, today); !v.ReviewReady {
		return repository.ErrLaunchUnfinished
	}
	var follow *repository.LaunchFollowUp
	switch decision {
	case domain.LaunchContinue:
		follow = &repository.LaunchFollowUp{Title: "Weekly review: run next week's launch plan", Notes: "Decision: continue. " + note, Due: today.AddDate(0, 0, 7)}
	case domain.LaunchChange:
		follow = &repository.LaunchFollowUp{Title: "Weekly review: change one thing, then retest", Notes: "Decision: change. " + note, Due: today.AddDate(0, 0, 7)}
	}
	if follow != nil {
		follow.Notes = strings.TrimSpace(follow.Notes)
	}
	return s.repo.Review(ctx, workspaceID, g.ID, userID, outcome, decision, note, follow)
}
