package services

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// A schedule is kept in one of two ways: a line per shift, or a week's grid
// with names down the side, days across the top and "9-5" in the cells.
// Both are read here. Shifts are added as drafts: staff see nothing until
// the owner publishes the week, as with a shift added by hand.

const (
	clockText = `(?:noon|midnight|[0-9]{1,2}(?::[0-9]{2}){1,2}|[0-9]{3,4}|[0-9]{1,2})\s*(?:[ap]\.m\.|[ap]m?\b)?`
	dayPrefix = "on:" // a column that is a day: "on:Mon", "on:12/28"
)

var (
	clockShape = regexp.MustCompile(`^([0-9]{1,2}):?([0-9]{2})?(?::[0-9]{2})?\s*([ap])?`)
	clockRange = regexp.MustCompile(`(?i)(` + clockText + `)\s*(?:-|–|—|to|until)\s*(` + clockText + `)`)
	dayAndTime = regexp.MustCompile(`^(.*[0-9])[T ]+([0-9]{1,2}:[0-9]{2}.*)$`)
	weekdayDay = regexp.MustCompile(`(?i)^(?:mon|tue|wed|thu|fri|sat|sun)[a-z]*\.?,?\s+(.*[0-9].*)$`)
)

// notWorking are the cells of a grid that mean no shift.
var notWorking = map[string]bool{
	"off": true, "x": true, "-": true, "–": true, "—": true, "day off": true, "n/a": true, "na": true, "none": true, "0": true,
	"vacation": true, "pto": true, "holiday": true, "closed": true, "request off": true, "requested off": true, "rdo": true, "r/o": true, "leave": true, "sick": true,
}

// weekdayOf is 0 for Monday to 6 for Sunday, or -1.
func weekdayOf(s string) int {
	s = strings.TrimSuffix(nameKey(s), ".")
	for i := range 7 {
		full := strings.ToLower(time.Weekday((i + 1) % 7).String())
		if s == full || s == full[:3] || (len(s) == 4 || len(s) == 5) && strings.HasPrefix(full, s) {
			return i
		}
	}
	return -1
}

// dayColumn says whether a heading of a schedule is a day.
func dayColumn(h string) bool {
	if weekdayOf(h) >= 0 {
		return true
	}
	if m := weekdayDay.FindStringSubmatch(h); m != nil {
		h = m[1]
	}
	_, ok, _ := listDate(h, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), "US")
	return ok
}

// clock is one side of "9-5pm", in minutes after midnight. free is set when
// neither am nor pm is known, so it could be twelve hours later.
type clock struct {
	min  int
	free bool
	h24  bool // written as a 24-hour time: 17:00, 09:00
}

func readClock(s string) (clock, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "noon":
		return clock{min: 720}, true
	case "midnight":
		return clock{}, true
	}
	// Excel stores a time as a part of the day.
	if f, err := strconv.ParseFloat(s, 64); err == nil && strings.Contains(s, ".") && f > 0 && f < 1 {
		return clock{min: int(math.Round(f * 1440)), h24: true}, true
	}
	m := clockShape.FindStringSubmatch(s)
	if m == nil {
		return clock{}, false
	}
	if !strings.Contains(s, ":") && m[2] == "" && len(s) == 3 && m[3] == "" {
		m[1], m[2] = s[:1], s[1:] // 930
	} else if !strings.Contains(s, ":") && len(m[1]) == 2 && m[2] == "" && len(digits(s)) == 3 {
		d := digits(s) // 930am
		m[1], m[2] = d[:1], d[1:]
		m[3] = ""
		if strings.Contains(s, "a") {
			m[3] = "a"
		} else if strings.Contains(s, "p") {
			m[3] = "p"
		}
	}
	h, mins := atoi(m[1]), atoi(m[2])
	if h > 24 || mins > 59 || h == 24 && mins > 0 {
		return clock{}, false
	}
	switch {
	case m[3] != "":
		if h < 1 || h > 12 {
			return clock{}, false
		}
		h %= 12
		if m[3] == "p" {
			h += 12
		}
		return clock{min: h*60 + mins}, true
	case h > 12 || h == 0 || m[1][0] == '0':
		return clock{min: h%24*60 + mins, h24: true}, true
	}
	return clock{min: h%12*60 + mins, free: true}, true
}

// clockPair reads a start and an end. guessed is set when neither had am or
// pm, so the owner is asked to look: "9-5" is read as 9am to 5pm.
func clockPair(a, b string) (start, end int, guessed, ok bool) {
	s, ok1 := readClock(a)
	e, ok2 := readClock(b)
	if !ok1 || !ok2 {
		return 0, 0, false, false
	}
	if s.h24 && e.free || e.h24 && s.free {
		// 24-hour times: 9:00-17:00. Only 12 needs its hours back.
		for _, c := range []*clock{&s, &e} {
			if c.free && c.min < 60 {
				c.min += 720
			}
			c.free = false
		}
	}
	if s.free && e.free {
		guessed = true
		if s.min < 360 { // 12 is noon, 1 to 5 are in the afternoon
			s.min += 720
		}
		s.free = false
	}
	// What is still open is the choice that makes the shorter shift.
	span := func(x, y int) int { return (y-x+1439)%1440 + 1 }
	if e.free && span(s.min, e.min+720) < span(s.min, e.min) {
		e.min += 720
	}
	if s.free && span(s.min+720, e.min) < span(s.min, e.min) {
		s.min += 720
	}
	return s.min, e.min % 1440, guessed, true
}

// shiftTime is one shift read from a cell.
type shiftTime struct {
	start, end int
	guessed    bool
}

// readTimes reads "9-1, 5-9 Cashier". rest is the text that isn't a time.
func readTimes(cell string) (times []shiftTime, rest string, ok bool) {
	ok = true
	rest = clockRange.ReplaceAllStringFunc(cell, func(m string) string {
		p := clockRange.FindStringSubmatch(m)
		s, e, g, good := clockPair(p[1], p[2])
		ok = ok && good
		times = append(times, shiftTime{s, e, g})
		return " "
	})
	rest = strings.Trim(strings.Join(strings.Fields(strings.NewReplacer(",", " ", ";", " ", "/", " ", "&", " ", "+", " ", "(", " ", ")", " ").Replace(rest)), " "), "-– ")
	if strings.EqualFold(rest, "and") {
		rest = ""
	}
	return times, rest, ok && len(times) > 0 && digits(rest) == ""
}

func clockOf(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }

func (s *ListImportService) planShifts(ctx context.Context, workspaceID int, plan *ListPlan, recs []listRec) error {
	loc := config.BusinessLocation(ctx, s.Location)
	country := config.BusinessCountry(ctx)
	staff, err := s.Staff.ListStaff(ctx, workspaceID)
	if err != nil {
		return err
	}
	names, labels := newStaffNames(staff)
	monday := plan.Week

	// The day a column or a cell means. A weekday is in the chosen week.
	dayOf := func(v string) (time.Time, string) {
		if i := weekdayOf(v); i >= 0 {
			return monday.AddDate(0, 0, i), ""
		}
		if m := weekdayDay.FindStringSubmatch(v); m != nil {
			v = m[1]
		}
		d, ok, bad := listDate(v, plan.Day, country)
		switch {
		case bad != "":
			return d, bad
		case !ok:
			return d, "The date can't be read. Write it such as 2026-12-31."
		case !dayHasYear(v, plan.Day, country):
			// Without a year it is the one nearest the chosen week.
			for _, y := range []int{-1, 1} {
				if o := d.AddDate(y, 0, 0); o.Day() == d.Day() && o.Sub(monday).Abs() < d.Sub(monday).Abs() {
					d = o
				}
			}
		}
		if d.Before(plan.Day.AddDate(-1, 0, 0)) || d.After(plan.Day.AddDate(1, 0, 0)) {
			return d, "This date is more than a year away. Check it."
		}
		return d, ""
	}

	type entry struct {
		rec                   listRec
		who, day, cell, start string
		end, position, notes  string
		columnDay             bool
	}
	var entries []entry
	off := 0
	for _, rec := range recs {
		if rec.cols == nil {
			c := append(append([]string{}, rec.cells...), "", "", "", "")
			entries = append(entries, entry{rec: rec, who: c[0], day: c[1], cell: c[2], position: strings.TrimSpace(strings.Join(c[3:], " "))})
			continue
		}
		e := entry{rec: rec, who: rec.get("staff"), day: rec.get("date"), cell: rec.get("times"), start: rec.get("start"), end: rec.get("end"),
			position: rec.get("position"), notes: rec.get("notes")}
		grid := false
		for i, col := range rec.cols {
			h, isDay := strings.CutPrefix(col, dayPrefix)
			if !isDay {
				continue
			}
			grid = true
			if v := rec.cells[i]; v == "" || notWorking[nameKey(v)] {
				if v != "" {
					off++
				}
				continue
			}
			g := e
			g.day, g.cell, g.columnDay = h, rec.cells[i], true
			entries = append(entries, g)
		}
		if !grid {
			if notWorking[nameKey(e.cell)] || notWorking[nameKey(e.start)] {
				off++
				continue
			}
			entries = append(entries, e)
		}
	}
	if off > 0 {
		plan.Warn = append(plan.Warn, fmt.Sprintf("%d marked as off, so no shift there.", off))
	}

	// What is there already, a day wider on both sides for night shifts.
	from, to := monday, monday.AddDate(0, 0, 7)
	for _, e := range entries {
		if d, bad := dayOf(e.day); bad == "" {
			if d.Before(from) {
				from = d
			}
			if !d.Before(to) {
				to = d.AddDate(0, 0, 1)
			}
		}
	}
	have, err := s.Schedule.repo.List(ctx, workspaceID, 0, config.BusinessDayStart(from.AddDate(0, 0, -2), loc), config.BusinessDayStart(to.AddDate(0, 0, 2), loc), false)
	if err != nil {
		return err
	}
	busy := map[int][]domain.Shift{}
	for _, h := range have {
		busy[h.StaffID] = append(busy[h.StaffID], h)
	}
	here := len(have)
	guesses := 0

	for _, e := range entries {
		problem := ""
		fail := func(msg string) {
			if problem == "" {
				problem = msg
			}
		}
		id, ok := names[nameKey(e.who)]
		name := e.who
		switch {
		case nameKey(e.who) == "":
			fail("Write who works this shift.")
		case !ok:
			fail("Nobody on your staff list is called " + e.who + ". Add them to your staff first.")
		case id < 0:
			fail("More than one person is called " + e.who + ". Use the full name.")
		default:
			name = labels[id]
		}
		d, bad := dayOf(e.day)
		if e.day == "" {
			// "2026-12-28 09:00" as the start holds the day too.
			if m := dayAndTime.FindStringSubmatch(e.start); m != nil {
				d, bad = dayOf(m[1])
			} else {
				bad = "Write the day of this shift."
			}
		}
		if bad != "" {
			fail(bad)
		}
		for _, v := range []*string{&e.start, &e.end} {
			if m := dayAndTime.FindStringSubmatch(*v); m != nil {
				*v = m[2]
			}
		}
		var times []shiftTime
		position := e.position
		if e.cell != "" {
			var rest string
			if times, rest, ok = readTimes(e.cell); !ok {
				fail("The hours “" + e.cell + "” can't be read. Write them such as 9am-5pm.")
			} else if rest != "" && position == "" {
				position = rest
			} else if rest != "" && !strings.EqualFold(rest, position) {
				e.notes = strings.TrimSpace(rest + " " + e.notes)
			}
		} else if a, b, g, ok := clockPair(e.start, e.end); ok {
			times = []shiftTime{{a, b, g}}
		} else {
			fail("Write a start and an end time, such as 9am and 5pm.")
		}
		if len(times) == 0 {
			times = []shiftTime{{}}
		}
		for _, t := range times {
			row := ListRow{Line: e.rec.line, Name: name, cells: [][]string{e.rec.cells}}
			why := problem
			if bad == "" && e.day+e.start != "" {
				row.Details = append(row.Details, d.Format("Mon, Jan 2, 2006"))
			}
			var sh domain.Shift
			if why == "" {
				var errs TaskErrors
				sh, errs = s.Schedule.parse(ShiftInput{WorkspaceID: workspaceID, StaffID: id, Date: d.Format(time.DateOnly),
					Start: clockOf(t.start), End: clockOf(t.end), Position: position, Notes: e.notes}, loc)
				for _, f := range []string{"staff", "date", "start", "end", "position", "notes"} {
					if errs[f] != "" && why == "" {
						why = errs[f]
					}
				}
				hours := clockLabel(sh.Start.In(loc)) + " – " + clockLabel(sh.End.In(loc))
				row.Details = append(row.Details, hours, position)
			} else if e.cell != "" {
				row.Details = append(row.Details, e.cell)
			}
			row.Outcome = ListAdd
			if why == "" {
				for i, b := range busy[id] {
					where := "on the schedule"
					if i >= here || b.ID == 0 {
						where = "in this list"
					}
					if b.Start.Equal(sh.Start) && b.End.Equal(sh.End) {
						row.Outcome, row.Reason = ListSkip, "This shift is already "+where+"."
						break
					}
					if sh.Overlaps(b) {
						why = fmt.Sprintf("%s already works %s – %s %s.", name, clockLabel(b.Start.In(loc)), clockLabel(b.End.In(loc)), where)
					}
				}
			}
			if row.Outcome != ListSkip && why != "" {
				row.Outcome, row.Reason = ListFix, why
			}
			if row.Outcome == ListAdd {
				if t.guessed {
					guesses++
				}
				if d.Before(plan.Day) {
					row.Notes = append(row.Notes, "This day has passed.")
				}
				row.shift = sh
				busy[id] = append(busy[id], sh)
			}
			plan.Rows = append(plan.Rows, row)
		}
	}
	if guesses > 0 {
		plan.Warn = append(plan.Warn, fmt.Sprintf("%d had no am or pm. Hours like 9-5 are read as 9am to 5pm: please check the times below, and write am or pm to change one.", guesses))
	}
	return nil
}

func init() {
	listHeadings[ListShifts] = map[string]string{
		"staff": "staff", "name": "staff", "employee": "staff", "employee name": "staff", "staff name": "staff", "staff member": "staff", "team member": "staff", "who": "staff",
		"date": "date", "day": "date", "shift date": "date", "work date": "date",
		"start": "start", "start time": "start", "from": "start", "in": "start", "time in": "start", "shift start": "start", "begin": "start",
		"end": "end", "end time": "end", "to": "end", "out": "end", "time out": "end", "shift end": "end", "finish": "end",
		"shift": "times", "time": "times", "times": "times", "hours": "times", "schedule": "times",
		"position": "position", "role": "position", "job": "position", "station": "position", "job title": "position",
		"notes": "notes", "note": "notes", "comments": "notes",
	}
}
