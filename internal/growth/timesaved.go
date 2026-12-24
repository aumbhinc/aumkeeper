package growth

// Owner time saved by the recommendations and the brief (#1576), from timed
// attempts by people who agreed to it. Nothing here estimates: a task with
// too few people behind it has no figure.

// AdviceTasks are done twice in a session: the usual way ("dashboard"), and
// with /advice or /brief ("direct").
var AdviceTasks = []Task{
	{"find-reorder", "Find what to reorder, and how many"},
	{"find-loss", "Find a product that loses money"},
	{"review-week", "Say how last week went against the week before"},
	{"plan-tomorrow", "List what needs doing tomorrow"},
}

// AllTasks is every task that can be timed.
func AllTasks() []Task { return append(append([]Task(nil), Tasks...), AdviceTasks...) }

// MinTimedPeople is how many people must have finished their first try each way
// before the two are compared (#1223's validation protocol: 5 to 8).
const MinTimedPeople = 5

// Saved compares people's first tries at one task, done both ways. Second
// tries are faster whatever the page, so they don't count.
type Saved struct {
	Label                      string
	UsualPeople, NewPeople     int
	UsualSeconds, NewSeconds   float64 // medians of finished first tries
	UsualFinished, NewFinished int64   // percent
	// Known is false while too few people did it either way.
	Known bool
	// FewerFinished is set when a smaller share finished the new way. Those
	// who gave up have no time, so no saving can be claimed.
	FewerFinished bool
}

// SavedSeconds is how much less time the new way took, negative when it
// took more. It means nothing unless Known and not
// FewerFinished.
func (s Saved) SavedSeconds() float64 { return s.UsualSeconds - s.NewSeconds }

// TimeSaved pairs the report's rows for each task in AdviceTasks.
func TimeSaved(rows []TaskRow) []Saved {
	var out []Saved
	for _, t := range AdviceTasks {
		s := Saved{Label: t.Label}
		for _, r := range rows {
			if r.Task != t.Key {
				continue
			}
			if r.Method == "direct" {
				s.NewPeople, s.NewSeconds, s.NewFinished = r.FirstFinished, r.FirstSeconds, Rate(int64(r.FirstFinished), int64(r.FirstTried))
			} else {
				s.UsualPeople, s.UsualSeconds, s.UsualFinished = r.FirstFinished, r.FirstSeconds, Rate(int64(r.FirstFinished), int64(r.FirstTried))
			}
		}
		s.Known = s.UsualPeople >= MinTimedPeople && s.NewPeople >= MinTimedPeople
		s.FewerFinished = s.NewFinished < s.UsualFinished
		out = append(out, s)
	}
	return out
}
