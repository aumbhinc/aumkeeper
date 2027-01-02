package services

import (
	"context"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/domain"
)

// Warnings from the business's own hours and rules (#1822). All of them
// can be acknowledged: the owner decides.
const (
	// WarnUncovered: open hours with nobody, or too few people, on.
	WarnUncovered = "uncovered"
	// WarnRest: less time off between two shifts than the business wants.
	WarnRest = "rest"
	// WarnLongDay: an hourly person has more hours in a day than the
	// business's daily limit.
	WarnLongDay = "long-day"
	// WarnNotice: the week is being published later than the business wants.
	WarnNotice = "notice"
)

// Rules returns the business's open hours and scheduling rules.
func (s *ScheduleService) Rules(ctx context.Context, workspaceID int) (domain.ScheduleRules, error) {
	return s.repo.Rules(ctx, workspaceID)
}

// SaveRules replaces them. ErrInvalidInput when a number is out of range.
func (s *ScheduleService) SaveRules(ctx context.Context, workspaceID int, r domain.ScheduleRules) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	for _, d := range r.Days {
		if !d.Valid() {
			return ErrInvalidInput
		}
	}
	if r.RestHours < 0 || r.RestHours > 24 || r.DailyHours < 0 || r.DailyHours > 24 || r.NoticeDays < 0 || r.NoticeDays > 60 {
		return ErrInvalidInput
	}
	return s.repo.SaveRules(ctx, workspaceID, r)
}

// ruleWarnings checks the week starting at start (a Monday in loc) against
// the business's rules. shifts also holds the days around it, as in
// weekWarnings.
func ruleWarnings(shifts []domain.Shift, staff []StaffPay, rules domain.ScheduleRules, start time.Time, loc *time.Location, now time.Time) []ScheduleWarning {
	if !rules.Saved {
		return nil
	}
	planned, drafts := false, false
	for _, sh := range shifts {
		if startsInWeek(sh, start) {
			planned = true
			drafts = drafts || !sh.Published
		}
	}
	if !planned {
		return nil
	}
	active := map[int]StaffPay{}
	for _, p := range staff {
		if p.Active {
			active[p.ID] = p
		}
	}
	coverage := make([]domain.Shift, 0, len(shifts))
	for _, sh := range shifts {
		if _, ok := active[sh.StaffID]; ok {
			coverage = append(coverage, sh)
		}
	}
	out := uncoveredWarnings(coverage, rules, start, loc)
	byStaff := shiftsByStaff(shifts)
	for _, id := range sortedKeys(byStaff) {
		p, ok := active[id]
		if !ok {
			continue // already told to give these shifts to someone else
		}
		list := byStaff[id]
		if w, ok := restWarning(p, list, rules.RestHours, start, loc); ok {
			out = append(out, w)
		}
		if w, ok := longDayWarning(p, list, rules.DailyHours, start, loc); ok {
			out = append(out, w)
		}
	}
	if due := start.AddDate(0, 0, -rules.NoticeDays); rules.NoticeDays > 0 && drafts && now.After(due) {
		out = append(out, ScheduleWarning{Key: WarnNotice + ":" + itoa(rules.NoticeDays) + ":" + start.In(loc).Format(time.DateOnly), Kind: WarnNotice,
			Message: "Your rule is to publish " + countOf(rules.NoticeDays, "day") + " ahead. For this week that was " + due.In(loc).Format("Mon, Jan 2") + "."})
	}
	return out
}

// uncoveredWarnings names the open hours without enough people, one warning
// per day. The hours are part of the key, so accepting one gap is not
// accepting a bigger one later.
func uncoveredWarnings(shifts []domain.Shift, rules domain.ScheduleRules, start time.Time, loc *time.Location) []ScheduleWarning {
	type window struct {
		from, to time.Time
		people   int
	}
	first := start.In(loc)
	at := func(day, minute int) time.Time {
		return time.Date(first.Year(), first.Month(), first.Day()+day, 0, minute, 0, 0, loc)
	}
	var open []window
	var edges []time.Time
	for i, d := range rules.Days {
		if d.Closed {
			continue
		}
		w := window{at(i, d.Open), at(i, d.Close), d.People}
		open, edges = append(open, w), append(edges, w.from, w.to)
	}
	for _, sh := range shifts {
		edges = append(edges, sh.Start, sh.End)
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].Before(edges[j]) })

	type gap struct {
		from, to   time.Time
		have, need int
	}
	var gaps []gap
	for i := 1; i < len(edges); i++ {
		from, to := edges[i-1], edges[i]
		if !from.Before(to) {
			continue
		}
		need, on := 0, map[int]bool{}
		for _, w := range open {
			if !w.from.After(from) && !w.to.Before(to) {
				need = max(need, w.people)
			}
		}
		for _, sh := range shifts {
			if !sh.Start.After(from) && !sh.End.Before(to) {
				on[sh.StaffID] = true
			}
		}
		if len(on) >= need {
			continue
		}
		if n := len(gaps); n > 0 && gaps[n-1].to.Equal(from) && gaps[n-1].have == len(on) && gaps[n-1].need == need {
			gaps[n-1].to = to
			continue
		}
		gaps = append(gaps, gap{from, to, len(on), need})
	}

	var out []ScheduleWarning
	for i := 0; i < len(gaps); {
		day := dateOnly(gaps[i].from.In(loc))
		key := WarnUncovered + ":" + day.Format(time.DateOnly)
		var none, few []string
		for ; i < len(gaps) && dateOnly(gaps[i].from.In(loc)).Equal(day); i++ {
			g := gaps[i]
			span := spanLabel(g.from, g.to, loc)
			key += ":" + itoa(int(g.from.Unix()/60)) + "-" + itoa(int(g.to.Unix()/60)) + "x" + itoa(g.need-g.have)
			if g.have == 0 {
				none = append(none, span)
			} else {
				few = append(few, span+" ("+itoa(g.have)+" of "+itoa(g.need)+")")
			}
		}
		var parts []string
		if len(none) > 0 {
			parts = append(parts, "nobody is scheduled "+joinAnd(none))
		}
		if len(few) > 0 {
			parts = append(parts, "too few people "+joinAnd(few))
		}
		out = append(out, ScheduleWarning{Key: key, Kind: WarnUncovered,
			Message: day.Format("Monday, Jan 2") + ": " + strings.Join(parts, "; ") + "."})
	}
	return out
}

// overlapsIntoNextWeek finds people whose shift this week runs into one of
// theirs that starts next week. coverageWarnings sees the other overlaps.
func overlapsIntoNextWeek(shifts []domain.Shift, start time.Time, loc *time.Location) []ScheduleWarning {
	var out []ScheduleWarning
	byStaff := shiftsByStaff(shifts)
	for _, id := range sortedKeys(byStaff) {
		for i, a := range byStaff[id] {
			if !startsInWeek(a, start) {
				continue
			}
			for _, b := range byStaff[id][i+1:] {
				if !startsInWeek(b, start) && b.Start.Before(a.End) {
					out = append(out, overlapWarning(a, b, loc))
				}
			}
		}
	}
	return out
}

// restWarning names the short breaks next to a shift of this week, also
// when the other shift is in the week before or after.
func restWarning(p StaffPay, list []domain.Shift, rest int, start time.Time, loc *time.Location) (ScheduleWarning, bool) {
	if rest <= 0 {
		return ScheduleWarning{}, false
	}
	key := WarnRest + ":" + itoa(p.ID) + ":" + itoa(rest)
	var parts []string
	for i := 1; i < len(list); i++ {
		a, b := list[i-1], list[i]
		off := b.Start.Sub(a.End)
		// No time off at all is one long stretch or an overlap, which has
		// its own warning.
		if off <= 0 || off >= time.Duration(rest)*time.Hour || !startsInWeek(a, start) && !startsInWeek(b, start) {
			continue
		}
		key += ":" + itoa(int(a.End.Unix()/60)) + "-" + itoa(int(b.Start.Unix()/60))
		parts = append(parts, hoursNumber(off)+" hours off between "+shiftLabel(a, loc)+" and "+shiftLabel(b, loc))
	}
	if len(parts) == 0 {
		return ScheduleWarning{}, false
	}
	return ScheduleWarning{Key: key, Kind: WarnRest,
		Message: p.Name + " has only " + joinAnd(parts) + ". Your rule is " + countOf(rest, "hour") + "."}, true
}

func longDayWarning(p StaffPay, list []domain.Shift, limit int, start time.Time, loc *time.Location) (ScheduleWarning, bool) {
	if limit <= 0 || !p.Hourly {
		return ScheduleWarning{}, false
	}
	var days []string
	total := map[string]time.Duration{}
	for _, sh := range list {
		if !startsInWeek(sh, start) {
			continue
		}
		d := sh.Start.In(loc).Format("2006-01-02 Mon")
		if _, seen := total[d]; !seen {
			days = append(days, d)
		}
		total[d] += sh.End.Sub(sh.Start)
	}
	key := WarnLongDay + ":" + itoa(p.ID) + ":" + itoa(limit)
	var parts []string
	for _, d := range days {
		if total[d] <= time.Duration(limit)*time.Hour {
			continue
		}
		key += ":" + d[:10] + "-" + itoa(int(total[d].Minutes()))
		parts = append(parts, hoursNumber(total[d])+" hours on "+d[11:])
	}
	if len(parts) == 0 {
		return ScheduleWarning{}, false
	}
	return ScheduleWarning{Key: key, Kind: WarnLongDay,
		Message: p.Name + " is scheduled " + joinAnd(parts) + ", over your " + itoa(limit) + "-hour day. Overtime pay may apply."}, true
}

// suggestRest is the time off a suggestion leaves when the business has set
// no rule of its own, so it never proposes a closing and an opening shift
// back to back.
const suggestRest = 8

// suggestCover looks for one shift to take off someone over the weekly
// overtime line, and a person who could have it: active, not scheduled at
// that time, rested, and still within the line afterwards. It only knows
// the schedule, so it says that and no more. ok is false when nobody fits.
func suggestCover(id int, shifts []domain.Shift, staff []StaffPay, rules domain.ScheduleRules, start time.Time, loc *time.Location, now time.Time) (text string, shiftID int, ok bool) {
	rest := time.Duration(rules.RestHours) * time.Hour
	if rest == 0 {
		rest = suggestRest * time.Hour
	}
	byStaff := shiftsByStaff(shifts)
	week := func(id int) (d time.Duration) {
		for _, sh := range byStaff[id] {
			if startsInWeek(sh, start) {
				d += sh.End.Sub(sh.Start)
			}
		}
		return d
	}
	over := week(id) - OvertimeThreshold
	if over <= 0 {
		return "", 0, false
	}
	var from, to StaffPay
	var best domain.Shift
	better := func(sh domain.Shift, p StaffPay) bool {
		if !ok {
			return true
		}
		a, b := sh.End.Sub(sh.Start), best.End.Sub(best.Start)
		if a != b {
			// The shortest shift that ends the overtime, else the longest.
			if (a >= over) != (b >= over) {
				return a >= over
			}
			return (a < b) == (a >= over)
		}
		if x, y := week(p.ID), week(to.ID); x != y {
			return x < y
		}
		return sh.Start.Before(best.Start)
	}
	for _, p := range staff {
		if p.ID == id {
			from = p
		}
	}
	for _, sh := range byStaff[id] {
		if !startsInWeek(sh, start) || sh.Start.Before(now) {
			continue
		}
	next:
		for _, p := range staff {
			if p.ID == id || !p.Active || week(p.ID)+sh.End.Sub(sh.Start) > OvertimeThreshold {
				continue
			}
			for _, o := range byStaff[p.ID] {
				if o.Start.Before(sh.End.Add(rest)) && sh.Start.Before(o.End.Add(rest)) {
					continue next
				}
			}
			if better(sh, p) {
				best, to, ok = sh, p, true
			}
		}
	}
	if !ok {
		return "", 0, false
	}
	left := week(id) - best.End.Sub(best.Start)
	return to.Name + " has " + hoursNumber(week(to.ID)) + " hours and isn't scheduled " + shiftLabel(best, loc) + ". Giving " + to.Name +
		" that shift would leave " + from.Name + " with " + hoursNumber(left) + ".", best.ID, true
}

// startsInWeek reports whether a shift counts as part of the week starting
// at start: a shift belongs to the week it starts in.
func startsInWeek(sh domain.Shift, start time.Time) bool {
	return !sh.Start.Before(start) && sh.Start.Before(start.AddDate(0, 0, 7))
}

// shiftsByStaff groups shifts by person, in start order.
func shiftsByStaff(shifts []domain.Shift) map[int][]domain.Shift {
	out := map[int][]domain.Shift{}
	for _, sh := range shifts {
		out[sh.StaffID] = append(out[sh.StaffID], sh)
	}
	for _, list := range out {
		sort.Slice(list, func(i, j int) bool { return list[i].Start.Before(list[j].Start) })
	}
	return out
}

func sortedKeys(m map[int][]domain.Shift) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// spanLabel is "2am–6am", with the day named again when it ends on another.
func spanLabel(from, to time.Time, loc *time.Location) string {
	f, t := from.In(loc), to.In(loc)
	end := clockLabel(t)
	if t.Hour() == 0 && t.Minute() == 0 {
		end = "midnight"
		t = t.Add(-time.Minute)
	}
	if !dateOnly(f).Equal(dateOnly(t)) {
		end = t.Format("Mon ") + end
	}
	begin := clockLabel(f)
	if f.Hour() == 0 && f.Minute() == 0 {
		begin = "midnight"
	}
	return begin + "–" + end
}

func joinAnd(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

func countOf(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return itoa(n) + " " + one + "s"
}
