// Package routines describes work that comes back: how often it is due,
// what proves it was done, and ready-made packages of it for a kind of
// business (#1405). It is plain Go: it reads no database and creates no
// tasks. Everything here is a proposal until an owner approves it.
package routines

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
)

// Unit is what a cadence counts in.
type Unit string

const (
	Minutes    Unit = "minutes"
	Days       Unit = "days"
	Weeks      Unit = "weeks"
	Months     Unit = "months"
	ShiftStart Unit = "shift start"
	ShiftEnd   Unit = "shift end"
	OnEvent    Unit = "event"
)

// MinMinutes is the shortest gap between two rounds.
const MinMinutes = 15

// ShiftEndLead is how long before a shift ends its closing work appears.
const ShiftEndLead = time.Hour

// Events are the things a person can report that start a routine.
var Events = []string{
	"fire", "gas_smell", "medical", "incident", "fuel_spill", "hazard", "severe_weather", "equipment_failure", "power_outage", "no_water", "illness",
	"delivery", "cold_delivery", "fuel_delivery", "low_stock", "customer_complaint", "inspection_visit",
}

// Emergencies are the events managers are emailed about at once, the most
// serious first. It is a fixed list: a delivery or a broken screen is
// critical work, but nobody is in danger. Those are emailed only when late.
var Emergencies = []string{
	"fire", "gas_smell", "incident", "medical", "severe_weather", "fuel_spill", "power_outage", "no_water", "illness", "hazard",
}

// Cadence is how often a routine comes back. Build one with ParseCadence.
type Cadence struct {
	Unit  Unit
	Every int // of Unit; 1 for shifts and events
	// Window limits a minutes cadence to part of the day. It may cross
	// midnight. Kitchen uses the business's kitchen hours instead, and
	// Night the hours of its night shift. The first round of the night comes
	// half a gap in, so the start and the end of the night wait equally long.
	Window  *Window
	Kitchen bool
	Night   bool
	// At is the time of day for days, weeks and months, in minutes after
	// midnight; AtKitchen replaces it with "open" or "close", and
	// BeforeNight, if not 0, with that many minutes before the night shift.
	At          int
	AtKitchen   string
	BeforeNight int
	Weekdays    []time.Weekday // weeks
	MonthDay    int            // months: 1 to 31, or the last day if shorter
	Month       time.Month     // months: the first month, 1 to 12
	Event       string
}

// Window is a time of day range in minutes after midnight. To may be
// before From, which means it ends the next day.
type Window struct{ From, To int }

func (w Window) minutes() int {
	n := w.To - w.From
	if n <= 0 {
		n += 24 * 60
	}
	return n
}

// Settings are the facts about a business that only its owner knows. A
// routine that needs one that is missing cannot run.
type Settings struct {
	ShiftStarts []int   // minutes after midnight, ascending
	Kitchen     *Window // when the kitchen cooks
}

// NightShift is the shift that covers 3 in the morning. With one long shift,
// or none given yet, only 22:00 to 06:00 counts as the night.
func (s Settings) NightShift() Window {
	if len(s.ShiftStarts) < 2 {
		return Window{From: 22 * 60, To: 6 * 60}
	}
	i := shiftAt(s.ShiftStarts, 3*60)
	return Window{From: s.ShiftStarts[i], To: s.ShiftStarts[(i+1)%len(s.ShiftStarts)]}
}

// ErrNoShifts and ErrNoKitchen say which fact is missing.
var (
	ErrNoShifts  = errors.New("the times your shifts start are needed")
	ErrNoKitchen = errors.New("your kitchen hours are needed")
)

// Missing reports the first setting c needs that s lacks.
func (c Cadence) Missing(s Settings) error {
	if (c.Unit == ShiftStart || c.Unit == ShiftEnd || c.Night || c.BeforeNight != 0) && len(s.ShiftStarts) == 0 {
		return ErrNoShifts
	}
	if (c.Kitchen || c.AtKitchen != "") && s.Kitchen == nil {
		return ErrNoKitchen
	}
	return nil
}

var (
	reEvery = regexp.MustCompile(`^every (\d+ )?(minute|hour|day|week|month)s?\b`)
	reClock = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)
	reNight = regexp.MustCompile(`^(\d{1,3}) minutes before night$`)
	reDay   = regexp.MustCompile(`^day (\d{1,2})$`)
	weekday = map[string]time.Weekday{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
	months  = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	short   = map[string]string{
		"hourly": "every 1 hours", "daily": "every 1 days", "weekly": "every 1 weeks",
		"monthly": "every 1 months", "quarterly": "every 3 months", "annually": "every 12 months",
	}
)

// ParseClock reads HH:MM as minutes after midnight.
func ParseClock(s string) (int, error) {
	m := reClock.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, fmt.Errorf("%q is not a time like 06:30", s)
	}
	h, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	return h*60 + min, nil
}

// ParseWindow reads HH:MM-HH:MM. Equal ends mean the whole day.
func ParseWindow(s string) (Window, error) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return Window{}, fmt.Errorf("%q is not a range like 06:00-22:00", s)
	}
	from, err := ParseClock(a)
	if err != nil {
		return Window{}, err
	}
	to, err := ParseClock(b)
	return Window{From: from, To: to}, err
}

// ParseShiftStarts reads "06:00, 14:00, 22:00" in any order.
func ParseShiftStarts(s string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(s, ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		m, err := ParseClock(part)
		if err != nil {
			return nil, err
		}
		if slices.Contains(out, m) {
			return nil, fmt.Errorf("%s is listed twice", clock(m))
		}
		out = append(out, m)
	}
	if len(out) == 0 || len(out) > 8 {
		return nil, errors.New("list 1 to 8 shift start times")
	}
	slices.Sort(out)
	return out, nil
}

// ParseCadence reads one line that a person, a spreadsheet or Aum can
// write. The forms are:
//
//	every 15 minutes | every 2 hours | hourly       [06:00-22:00 | kitchen | night]
//	daily | every 3 days                            [at 05:30 | at kitchen open | at kitchen close | at 30 minutes before night]
//	weekly | every 2 weeks                          on mon,thu [at 10:00]
//	monthly | quarterly | annually | every 6 months [in feb] on day 1 [at 09:00]
//	shift start | shift end
//	on delivery (see Events)
func ParseCadence(s string) (Cadence, error) {
	in := strings.ToLower(strings.Join(strings.Fields(s), " "))
	bad := func(why string) (Cadence, error) { return Cadence{}, fmt.Errorf("how often %q: %s", s, why) }
	switch in {
	case "":
		return bad("say how often")
	case "shift start", "shift end":
		return Cadence{Unit: Unit(in), Every: 1}, nil
	}
	if e, ok := strings.CutPrefix(in, "on "); ok {
		e = strings.ReplaceAll(e, " ", "_")
		if !slices.Contains(Events, e) {
			return bad("that is not something a person can report")
		}
		return Cadence{Unit: OnEvent, Every: 1, Event: e}, nil
	}
	first, tail, _ := strings.Cut(in, " ")
	if full, ok := short[first]; ok {
		in = strings.TrimSpace(full + " " + tail)
	}
	m := reEvery.FindStringSubmatch(in)
	if m == nil {
		return bad("use words like every 30 minutes, daily, weekly or shift start")
	}
	rest := strings.TrimSpace(in[len(m[0]):])
	n := 1
	if m[1] != "" {
		var err error
		if n, err = strconv.Atoi(strings.TrimSpace(m[1])); err != nil || n < 1 || n > 1440 {
			return bad("that number is out of range")
		}
	}
	c := Cadence{Every: n}

	if m[2] == "minute" || m[2] == "hour" {
		c.Unit = Minutes
		if m[2] == "hour" {
			c.Every *= 60
		}
		if c.Every < MinMinutes || c.Every > 24*60 {
			return bad("use 15 minutes to 24 hours")
		}
		switch rest {
		case "":
		case "kitchen":
			c.Kitchen = true
		case "night":
			c.Night = true
		default:
			w, err := ParseWindow(rest)
			if err != nil {
				return bad(err.Error())
			}
			c.Window = &w
		}
		return c, nil
	}

	c.Unit = Unit(m[2] + "s")
	if limit := map[Unit]int{Days: 31, Weeks: 26, Months: 12}[c.Unit]; n > limit {
		return bad(fmt.Sprintf("use at most %d %s", limit, c.Unit))
	}
	rest, at, hasAt := cutWord(rest, "at ")
	c.At = 9 * 60
	if hasAt {
		switch at {
		case "kitchen open", "kitchen close":
			c.AtKitchen = strings.TrimPrefix(at, "kitchen ")
		default:
			if m := reNight.FindStringSubmatch(at); m != nil {
				if c.BeforeNight, _ = strconv.Atoi(m[1]); c.BeforeNight < 1 || c.BeforeNight > 240 {
					return bad("use 1 to 240 minutes before night")
				}
				break
			}
			min, err := ParseClock(at)
			if err != nil {
				return bad(err.Error())
			}
			c.At = min
		}
	}
	rest, on, _ := cutWord(rest, "on ")
	rest, month, hasMonth := cutWord(rest, "in ")
	if rest != "" {
		return bad(fmt.Sprintf("%q is not understood", rest))
	}
	switch c.Unit {
	case Days:
		if on != "" || hasMonth {
			return bad("a daily routine takes only a time")
		}
	case Weeks:
		if hasMonth || on == "" {
			return bad("say which days, like on mon,thu")
		}
		for _, d := range strings.Split(on, ",") {
			wd, ok := weekday[strings.TrimSpace(d)]
			if !ok {
				return bad("use days like mon,thu")
			}
			if !slices.Contains(c.Weekdays, wd) {
				c.Weekdays = append(c.Weekdays, wd)
			}
		}
		slices.Sort(c.Weekdays)
	case Months:
		dm := reDay.FindStringSubmatch(on)
		if dm == nil {
			return bad("say which day of the month, like on day 1")
		}
		c.MonthDay, _ = strconv.Atoi(dm[1])
		if c.MonthDay < 1 || c.MonthDay > 31 {
			return bad("use a day from 1 to 31")
		}
		c.Month = time.January
		if hasMonth {
			i := slices.Index(months, month)
			if i < 0 {
				return bad("use a month like feb")
			}
			c.Month = time.Month(i + 1)
		}
	}
	return c, nil
}

// cutWord splits s at the last whole word sep ("at ", "on ", "in ").
func cutWord(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(" "+s, " "+sep)
	if i < 0 {
		return s, "", false
	}
	return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+len(sep):]), true
}

func clock(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }

// String is the canonical form; ParseCadence reads it back.
func (c Cadence) String() string {
	switch c.Unit {
	case ShiftStart, ShiftEnd:
		return string(c.Unit)
	case OnEvent:
		return "on " + c.Event
	case Minutes:
		s := fmt.Sprintf("every %d minutes", c.Every)
		if c.Every%60 == 0 {
			s = fmt.Sprintf("every %d hours", c.Every/60)
		}
		if c.Kitchen {
			s += " kitchen"
		} else if c.Night {
			s += " night"
		} else if c.Window != nil {
			s += " " + clock(c.Window.From) + "-" + clock(c.Window.To)
		}
		return s
	}
	s := fmt.Sprintf("every %d %s", c.Every, c.Unit)
	switch c.Unit {
	case Weeks:
		var d []string
		for _, w := range c.Weekdays {
			d = append(d, strings.ToLower(w.String()[:3]))
		}
		s += " on " + strings.Join(d, ",")
	case Months:
		s += fmt.Sprintf(" in %s on day %d", months[c.Month-1], c.MonthDay)
	}
	if c.AtKitchen != "" {
		return s + " at kitchen " + c.AtKitchen
	}
	if c.BeforeNight != 0 {
		return s + fmt.Sprintf(" at %d minutes before night", c.BeforeNight)
	}
	return s + " at " + clock(c.At)
}

// DefaultDue is how long after it appears a round is due when the routine
// does not say: before the next one for short gaps.
func (c Cadence) DefaultDue() time.Duration {
	switch c.Unit {
	case Minutes:
		return time.Duration(c.Every) * time.Minute
	case ShiftStart, ShiftEnd, OnEvent:
		return time.Hour
	case Days:
		return 4 * time.Hour
	case Weeks:
		return 24 * time.Hour
	default:
		return 7 * 24 * time.Hour
	}
}

// Latest returns the most recent time after after, up to and including
// now, that the routine came due. Only the latest matters: rounds that
// passed while nobody could see them are not invented afterwards.
//
// Times are instants, so an instant identifies one round even on the
// night the clocks change, and a shift or window may cross midnight.
func (c Cadence) Latest(after, now time.Time, loc *time.Location, s Settings) (time.Time, bool) {
	if c.Unit == OnEvent || c.Missing(s) != nil || !after.Before(now) {
		return time.Time{}, false
	}
	today := config.BusinessDate(now, loc)
	// A window or shift that started yesterday may still be running.
	first := config.BusinessDate(after, loc).AddDate(0, 0, -1)
	for day := today.AddDate(0, 0, 1); !day.Before(first); day = day.AddDate(0, 0, -1) {
		slots := c.onDay(day, loc, s)
		for i := len(slots) - 1; i >= 0; i-- {
			if t := slots[i]; !t.After(now) {
				if t.After(after) {
					return t, true
				}
				return time.Time{}, false
			}
		}
	}
	return time.Time{}, false
}

// Next lists up to n coming times after after, for a preview.
func (c Cadence) Next(after time.Time, n int, loc *time.Location, s Settings) []time.Time {
	var out []time.Time
	if c.Unit == OnEvent || c.Missing(s) != nil {
		return nil
	}
	day := config.BusinessDate(after, loc).AddDate(0, 0, -1)
	for i := 0; i < 800 && len(out) < n; i++ {
		for _, t := range c.onDay(day.AddDate(0, 0, i), loc, s) {
			if t.After(after) && len(out) < n && (len(out) == 0 || t.After(out[len(out)-1])) {
				out = append(out, t)
			}
		}
	}
	return out
}

// window is the part of the day a minutes cadence runs in, or nil for all.
func (c Cadence) window(s Settings) *Window {
	switch {
	case c.Kitchen:
		return s.Kitchen
	case c.Night:
		w := s.NightShift()
		return &w
	}
	return c.Window
}

// onDay lists, in order, the rounds that belong to a business day (its
// window or shift started on that date).
func (c Cadence) onDay(day time.Time, loc *time.Location, s Settings) []time.Time {
	at := func(d time.Time, min int) time.Time {
		return time.Date(d.Year(), d.Month(), d.Day(), min/60, min%60, 0, 0, loc)
	}
	switch c.Unit {
	case Minutes:
		w := c.window(s)
		start, end := config.BusinessDayStart(day, loc), config.BusinessDayStart(day.AddDate(0, 0, 1), loc)
		if w != nil && w.From != w.To {
			start = at(day, w.From)
			if w.To > w.From {
				end = at(day, w.To)
			} else {
				end = at(day.AddDate(0, 0, 1), w.To)
			}
		}
		if c.Night {
			start = start.Add(time.Duration(c.Every/2) * time.Minute)
		}
		// Steps are elapsed time, so the gap never grows when clocks change.
		var out []time.Time
		for t := start; t.Before(end); t = t.Add(time.Duration(c.Every) * time.Minute) {
			out = append(out, t)
		}
		return out
	case ShiftStart, ShiftEnd:
		var out []time.Time
		for i, m := range s.ShiftStarts {
			t := at(day, m)
			if c.Unit == ShiftEnd {
				end := at(day.AddDate(0, 0, 1), s.ShiftStarts[0])
				if i+1 < len(s.ShiftStarts) {
					end = at(day, s.ShiftStarts[i+1])
				}
				t = end.Add(-ShiftEndLead)
			}
			out = append(out, t)
		}
		return out
	}

	if !c.runsOn(day) {
		return nil
	}
	min := c.At
	if c.BeforeNight != 0 {
		min = s.NightShift().From - c.BeforeNight // may be the evening before
	}
	switch c.AtKitchen {
	case "open":
		min = s.Kitchen.From
	case "close":
		if s.Kitchen.To <= s.Kitchen.From {
			day = day.AddDate(0, 0, 1)
		}
		min = s.Kitchen.To
	}
	return []time.Time{at(day, min)}
}

// epoch is a Monday and a January 1st, so "every 2 weeks" and "quarterly"
// land on the same dates for everyone.
var epoch = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

func (c Cadence) runsOn(day time.Time) bool {
	since := int(day.Sub(epoch).Hours() / 24)
	mod := func(a, n int) int { return ((a % n) + n) % n }
	switch c.Unit {
	case Days:
		return mod(since, c.Every) == 0
	case Weeks:
		return mod((since-mod(since, 7))/7, c.Every) == 0 && slices.Contains(c.Weekdays, day.Weekday())
	case Months:
		last := time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
		n := (day.Year()-epoch.Year())*12 + int(day.Month()-c.Month)
		return mod(n, c.Every) == 0 && day.Day() == min(c.MonthDay, last)
	}
	return false
}

// PerDay is how many rounds an ordinary day has on average, so an owner
// can see the workload before saying yes.
func (c Cadence) PerDay(s Settings) float64 {
	switch c.Unit {
	case Minutes:
		w := c.window(s)
		n := 24 * 60
		if w != nil {
			n = w.minutes()
		}
		if c.Night {
			n -= c.Every / 2
		}
		return float64((n + c.Every - 1) / c.Every)
	case ShiftStart, ShiftEnd:
		return float64(len(s.ShiftStarts))
	case Days:
		return 1 / float64(c.Every)
	case Weeks:
		return float64(len(c.Weekdays)) / float64(7*c.Every)
	case Months:
		return 12 / (365.25 * float64(c.Every))
	}
	return 0
}

// shortestGap is the fewest minutes between two rounds. One allowed longer
// than this would be missed before it was due.
func (c Cadence) shortestGap() int {
	const day = 24 * 60
	switch c.Unit {
	case Minutes:
		return c.Every
	case ShiftStart, ShiftEnd:
		return day
	case Days:
		return c.Every * day
	case Weeks:
		gap := 7 * c.Every
		for i := 1; i < len(c.Weekdays); i++ {
			gap = min(gap, int(c.Weekdays[i]-c.Weekdays[i-1]))
		}
		if n := len(c.Weekdays); n > 1 && c.Every == 1 {
			gap = min(gap, 7-int(c.Weekdays[n-1]-c.Weekdays[0]))
		}
		return gap * day
	case Months:
		return c.Every * 28 * day
	}
	return 60 * day // events do not come back by themselves
}
