package services

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

var ErrShiftNotFound = errors.New("shift not found")

// ShiftInput is a shift as typed on the form, in the business's time zone.
type ShiftInput struct {
	WorkspaceID, StaffID int
	Date                 string // 2026-12-14
	Start, End           string // 09:00, 17:30 (an end at or before the start ends the next day)
	Position, Notes      string
}

// ScheduleDay is one day of the week view.
type ScheduleDay struct {
	Date    time.Time
	Shifts  []domain.Shift
	IsToday bool
}

// ScheduleRow is one staff member's week.
type ScheduleRow struct {
	StaffID   int
	Name      string
	Days      [7][]domain.Shift
	Hours     float64
	Cost      float64 // hourly staff only
	Overlap   bool
	HasShifts bool
}

// WeekSchedule is everything the week view shows.
type WeekSchedule struct {
	Start       time.Time // Monday 00:00 in the business's zone
	Days        [7]ScheduleDay
	Rows        []ScheduleRow
	Hours, Cost float64
	Drafts      int
	Shifts      int
}

// StaffPay is what the schedule needs to know about a staff member.
type StaffPay struct {
	ID     int
	Name   string
	Wage   float64
	Hourly bool
	Active bool
}

// ScheduleService plans shifts.
type ScheduleService struct {
	repo repository.ShiftRepository
	pay  repository.PayrollRepository
	now  func() time.Time
}

// NewScheduleService plans shifts; pay supplies names, status and wages.
func NewScheduleService(repo repository.ShiftRepository, pay repository.PayrollRepository) *ScheduleService {
	return &ScheduleService{repo: repo, pay: pay, now: time.Now}
}

// Team returns everyone who can be scheduled, with how they're paid.
func (s *ScheduleService) Team(ctx context.Context, workspaceID int) ([]StaffPay, error) {
	staff, err := s.pay.StaffPay(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := make([]StaffPay, 0, len(staff))
	for _, p := range staff {
		out = append(out, StaffPay{ID: p.ID, Name: p.Name, Wage: p.Wage,
			Hourly: p.Frequency == "" || p.Frequency == domain.PayHourly, Active: p.Status == "active"})
	}
	return out, nil
}

// Week builds the week starting at start (a Monday in loc). staff lists who
// gets a row; members see only published shifts.
func (s *ScheduleService) Week(ctx context.Context, workspaceID int, start time.Time, loc *time.Location, staff []StaffPay, publishedOnly bool) (WeekSchedule, error) {
	w := WeekSchedule{Start: start}
	end := start.AddDate(0, 0, 7)
	shifts, err := s.repo.List(ctx, workspaceID, 0, start, end, publishedOnly)
	if err != nil {
		return w, err
	}
	today := s.now().In(loc)
	for i := range w.Days {
		d := start.AddDate(0, 0, i)
		w.Days[i].Date = d
		w.Days[i].IsToday = d.Year() == today.Year() && d.YearDay() == today.YearDay()
	}
	rows := map[int]*ScheduleRow{}
	pay := map[int]StaffPay{}
	var order []int
	for _, p := range staff {
		pay[p.ID] = p
		if p.Active {
			rows[p.ID] = &ScheduleRow{StaffID: p.ID, Name: p.Name}
			order = append(order, p.ID)
		}
	}
	for _, sh := range shifts {
		row := rows[sh.StaffID]
		if row == nil { // inactive now, but scheduled this week
			row = &ScheduleRow{StaffID: sh.StaffID, Name: sh.StaffName}
			rows[sh.StaffID] = row
			order = append(order, sh.StaffID)
		}
		day := int(sh.Start.In(loc).Sub(start).Hours() / 24)
		if day < 0 || day > 6 {
			day = (int(sh.Start.In(loc).Weekday()) + 6) % 7
		}
		for _, other := range row.Days {
			for _, o := range other {
				if o.Overlaps(sh) {
					row.Overlap = true
				}
			}
		}
		row.Days[day] = append(row.Days[day], sh)
		w.Days[day].Shifts = append(w.Days[day].Shifts, sh)
		row.Hours += sh.Hours()
		row.HasShifts = true
		if p := pay[sh.StaffID]; p.Hourly {
			row.Cost += sh.Hours() * p.Wage
		}
		w.Shifts++
		if !sh.Published {
			w.Drafts++
		}
	}
	for _, id := range order {
		r := rows[id]
		w.Hours += r.Hours
		w.Cost += r.Cost
		w.Rows = append(w.Rows, *r)
	}
	// People with shifts first, then by name.
	sort.SliceStable(w.Rows, func(i, j int) bool {
		if w.Rows[i].HasShifts != w.Rows[j].HasShifts {
			return w.Rows[i].HasShifts
		}
		return strings.ToLower(w.Rows[i].Name) < strings.ToLower(w.Rows[j].Name)
	})
	return w, nil
}

func (s *ScheduleService) parse(in ShiftInput, loc *time.Location) (domain.Shift, TaskErrors) {
	errs := TaskErrors{}
	sh := domain.Shift{WorkspaceID: in.WorkspaceID, StaffID: in.StaffID,
		Position: strings.Join(strings.Fields(in.Position), " "), Notes: strings.TrimSpace(in.Notes)}
	if in.StaffID <= 0 {
		errs["staff"] = "Choose who works this shift."
	}
	day, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(in.Date), loc)
	if err != nil || day.Year() < 2000 || day.Year() > 2100 {
		errs["date"] = "Choose a date."
	}
	clock := func(v string) (int, bool) {
		t, err := time.Parse("15:04", strings.TrimSpace(v))
		if err != nil {
			return 0, false
		}
		return t.Hour()*60 + t.Minute(), true
	}
	startMin, ok1 := clock(in.Start)
	endMin, ok2 := clock(in.End)
	if !ok1 {
		errs["start"] = "Enter a start time like 09:00."
	}
	if !ok2 {
		errs["end"] = "Enter an end time like 17:00."
	}
	if utf8.RuneCountInString(sh.Position) > 60 {
		errs["position"] = "Keep the position to 60 characters."
	}
	if utf8.RuneCountInString(sh.Notes) > 300 {
		errs["notes"] = "Keep the note to 300 characters."
	}
	if len(errs) > 0 {
		return sh, errs
	}
	sh.Start = time.Date(day.Year(), day.Month(), day.Day(), startMin/60, startMin%60, 0, 0, loc)
	endDay := day
	if endMin <= startMin { // overnight
		endDay = day.AddDate(0, 0, 1)
	}
	sh.End = time.Date(endDay.Year(), endDay.Month(), endDay.Day(), endMin/60, endMin%60, 0, 0, loc)
	if h := sh.Hours(); h <= 0 || h > 24 {
		errs["end"] = "A shift can be up to 24 hours."
	}
	return sh, errs
}

// Add creates a draft shift.
func (s *ScheduleService) Add(ctx context.Context, in ShiftInput, loc *time.Location, userID int) (int, error) {
	sh, errs := s.parse(in, loc)
	if len(errs) > 0 {
		return 0, errs
	}
	id, err := s.repo.Create(ctx, sh, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return 0, TaskErrors{"staff": "Choose someone on your team."}
	}
	return id, err
}

// Update changes a shift and says whether staff still see it: a published
// shift goes back to draft when its person or times change.
func (s *ScheduleService) Update(ctx context.Context, id int, in ShiftInput, loc *time.Location) (published bool, err error) {
	sh, errs := s.parse(in, loc)
	if len(errs) > 0 {
		return false, errs
	}
	sh.ID = id
	published, err = s.repo.Update(ctx, sh)
	if errors.Is(err, repository.ErrNotFound) {
		if _, gerr := s.repo.Get(ctx, in.WorkspaceID, id); errors.Is(gerr, repository.ErrNotFound) {
			return false, ErrShiftNotFound
		}
		return false, TaskErrors{"staff": "Choose someone on your team."}
	}
	return published, err
}

// Get returns one shift.
func (s *ScheduleService) Get(ctx context.Context, workspaceID, id int) (domain.Shift, error) {
	sh, err := s.repo.Get(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return sh, ErrShiftNotFound
	}
	return sh, err
}

// Delete removes a shift.
func (s *ScheduleService) Delete(ctx context.Context, workspaceID, id int) error {
	err := s.repo.Delete(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrShiftNotFound
	}
	return err
}

// CopyPrevious copies last week's shifts into the week starting at start,
// as drafts, keeping each shift's local times (also across daylight-saving
// changes) and skipping any already there or for staff no longer active.
// It returns how many shifts it created.
func (s *ScheduleService) CopyPrevious(ctx context.Context, workspaceID int, start time.Time, loc *time.Location, userID int) (int, error) {
	prev, err := s.repo.List(ctx, workspaceID, 0, start.AddDate(0, 0, -7), start, false)
	if err != nil {
		return 0, err
	}
	have, err := s.repo.List(ctx, workspaceID, 0, start, start.AddDate(0, 0, 7), false)
	if err != nil {
		return 0, err
	}
	exists := map[string]bool{}
	for _, h := range have {
		exists[shiftKey(h.StaffID, h.Start)] = true
	}
	n := 0
	for _, p := range prev {
		ls, le := p.Start.In(loc), p.End.In(loc)
		ns := time.Date(ls.Year(), ls.Month(), ls.Day()+7, ls.Hour(), ls.Minute(), 0, 0, loc)
		ne := time.Date(le.Year(), le.Month(), le.Day()+7, le.Hour(), le.Minute(), 0, 0, loc)
		if exists[shiftKey(p.StaffID, ns)] || !ne.After(ns) {
			continue
		}
		cp := domain.Shift{WorkspaceID: workspaceID, StaffID: p.StaffID, Start: ns, End: ne, Position: p.Position, Notes: p.Notes}
		_, err := s.repo.Create(ctx, cp, userID)
		if errors.Is(err, repository.ErrNotFound) {
			continue // no longer active: don't schedule someone who left
		}
		if err != nil {
			return n, err
		}
		exists[shiftKey(p.StaffID, ns)] = true
		n++
	}
	return n, nil
}

func shiftKey(staffID int, t time.Time) string {
	return t.UTC().Format(time.RFC3339) + "#" + itoa(staffID)
}

// WorksBetween reports whether a published shift of the staff member covers
// any part of [from, to), including one that started the day before.
func (s *ScheduleService) WorksBetween(ctx context.Context, workspaceID, staffID int, from, to time.Time) (bool, error) {
	// A shift is at most 24 hours long (a day more covers a clock change).
	shifts, err := s.repo.List(ctx, workspaceID, staffID, from.Add(-48*time.Hour), to, true)
	if err != nil {
		return false, err
	}
	for _, sh := range shifts {
		if sh.End.After(from) {
			return true, nil
		}
	}
	return false, nil
}

// Upcoming returns a staff member's published shifts that haven't ended,
// over the next `days` days.
func (s *ScheduleService) Upcoming(ctx context.Context, workspaceID, staffID, days int) ([]domain.Shift, error) {
	now := s.now()
	shifts, err := s.repo.List(ctx, workspaceID, staffID, now.Add(-24*time.Hour), now.AddDate(0, 0, days), true)
	if err != nil {
		return nil, err
	}
	out := shifts[:0]
	for _, sh := range shifts {
		if sh.End.After(now) {
			out = append(out, sh)
		}
	}
	return out, nil
}
