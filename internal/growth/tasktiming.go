package growth

// Task timing for Operation Aum Direct (#1223, S0 #1224): a consented test
// session measures how long the seven benchmark tasks take, how many taps
// and errors they need, and whether they are finished or abandoned, so the
// Edit Mode slices can be judged against today's dashboard.
//
// Privacy: a run holds an opaque participant code (P1, P2, ...) chosen by
// the person running the session, the task, the method and numbers. No
// user, business, name, email, typed input, page address or page content
// is stored, and nothing is measured unless a session was started on
// /measure with consent.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"
)

// Task is one of the seven benchmark tasks.
type Task struct{ Key, Label string }

// Tasks lists the benchmark tasks in #1223's order.
var Tasks = []Task{
	{"change-price", "Change a price"},
	{"fix-name", "Fix a product name"},
	{"replace-photo", "Replace a product photo"},
	{"hide-sold-out", "Hide a sold-out item"},
	{"add-with-camera", "Add a product with the camera"},
	{"change-headline", "Change the store headline"},
	{"undo-change", "Undo a mistaken change"},
}

// TaskMethods are the ways a task can be done: today's dashboard (the
// baseline) and Edit Mode on the store once it exists.
var TaskMethods = []string{"dashboard", "direct"}

// TaskRun is one attempt at a task.
type TaskRun struct {
	Participant string
	Task        string
	Method      string
	Attempt     int // 1 or 2; the second attempt measures learning effort
	Finished    bool
	Duration    time.Duration
	Taps        int
	Errors      int
}

var participantRe = regexp.MustCompile(`^P[0-9]{1,3}$`)

// ValidParticipant reports whether p is a participant code: P and 1 to 3
// digits. Codes carry no name, so a session never stores who took part.
func ValidParticipant(p string) bool { return participantRe.MatchString(p) }

// ValidTask reports whether k is a benchmark task.
func ValidTask(k string) bool {
	for _, t := range AllTasks() {
		if t.Key == k {
			return true
		}
	}
	return false
}

func validMethod(m string) bool {
	for _, x := range TaskMethods {
		if x == m {
			return true
		}
	}
	return false
}

// TaskTimingRetentionDays is how long a timed attempt is kept. Older rows
// are deleted whenever a new attempt is recorded, and the consent page says
// so. Participant codes are pseudonymous (the facilitator knows who P1 is),
// so the rows don't outlive the study.
const TaskTimingRetentionDays = 180

// ErrInvalidRun is returned for a run outside the allowed values.
var ErrInvalidRun = errors.New("growth: invalid task run")

// Validate checks every field against the allowed values and ranges.
func (r TaskRun) Validate() error {
	switch {
	case !ValidParticipant(r.Participant), !ValidTask(r.Task), !validMethod(r.Method),
		r.Attempt < 1 || r.Attempt > 2,
		r.Duration < 0 || r.Duration > time.Hour,
		r.Taps < 0 || r.Taps > 10000,
		r.Errors < 0 || r.Errors > 1000:
		return ErrInvalidRun
	}
	return nil
}

// RecordTaskRun stores one run.
func RecordTaskRun(ctx context.Context, db DB, now time.Time, r TaskRun) error {
	if err := r.Validate(); err != nil {
		return err
	}
	outcome := "abandoned"
	if r.Finished {
		outcome = "finished"
	}
	_, err := db.Exec(ctx, `
		INSERT INTO task_timing_runs (participant, task, method, attempt, outcome, duration_ms, taps, errors, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		r.Participant, r.Task, r.Method, r.Attempt, outcome, r.Duration.Milliseconds(), r.Taps, r.Errors, now)
	if err != nil {
		return fmt.Errorf("record task run: %w", err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM task_timing_runs WHERE recorded_at < $1::timestamptz - make_interval(days => $2)`,
		now, TaskTimingRetentionDays); err != nil {
		return fmt.Errorf("prune task runs: %w", err)
	}
	return nil
}

// TaskRow is the report line for one task and method.
type TaskRow struct {
	Task, Label, Method string
	Runs, Finished      int
	Abandoned           int
	Errors              int
	Participants        int
	Finishers           int     // people with at least one finished attempt
	MedianSeconds       float64 // finished runs only; 0 when none
	MedianTaps          float64 // finished runs only
	// Learning is the median of each participant's second-attempt time
	// divided by their first, for finished first and second attempts; 0
	// when nobody has both.
	Learning float64
	// First attempts only, so that practice doesn't look like time saved
	// (#1576): how many people tried, how many finished, and their median.
	FirstTried, FirstFinished int
	FirstSeconds              float64
}

// Completion is the share of runs finished, in whole percent.
func (r TaskRow) Completion() int64 { return Rate(int64(r.Finished), int64(r.Runs)) }

// TaskReport returns one row per benchmark task for each method that has
// runs, in #1223's task order and then AdviceTasks. Medians are computed here, from every run,
// so small samples stay exact.
func TaskReport(ctx context.Context, db DB) ([]TaskRow, error) {
	rows, err := db.Query(ctx, `
		SELECT participant, task, method, attempt, outcome = 'finished', duration_ms, taps, errors
		FROM task_timing_runs`)
	if err != nil {
		return nil, fmt.Errorf("task report: %w", err)
	}
	defer rows.Close()
	type key struct{ task, method string }
	type acc struct {
		row    TaskRow
		secs   []float64
		taps   []float64
		people map[string]bool
		done   map[string]bool
		first  map[string]float64
		second map[string]float64
	}
	accs := map[key]*acc{}
	for rows.Next() {
		var p, task, method string
		var attempt, ms, taps, errs int
		var finished bool
		if err := rows.Scan(&p, &task, &method, &attempt, &finished, &ms, &taps, &errs); err != nil {
			return nil, fmt.Errorf("task report: %w", err)
		}
		k := key{task, method}
		a := accs[k]
		if a == nil {
			a = &acc{people: map[string]bool{}, done: map[string]bool{}, first: map[string]float64{}, second: map[string]float64{}}
			accs[k] = a
		}
		a.row.Runs++
		a.row.Errors += errs
		a.people[p] = true
		if attempt == 1 {
			a.row.FirstTried++
		}
		if !finished {
			a.row.Abandoned++
			continue
		}
		a.row.Finished++
		a.done[p] = true
		s := float64(ms) / 1000
		a.secs = append(a.secs, s)
		a.taps = append(a.taps, float64(taps))
		if attempt == 1 {
			a.first[p] = s
		} else {
			a.second[p] = s
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("task report: %w", err)
	}
	var out []TaskRow
	for _, m := range TaskMethods {
		for _, t := range AllTasks() {
			a := accs[key{t.Key, m}]
			if a == nil {
				continue
			}
			r := a.row
			r.Task, r.Label, r.Method = t.Key, t.Label, m
			r.Participants = len(a.people)
			r.Finishers = len(a.done)
			r.MedianSeconds = median(a.secs)
			r.MedianTaps = median(a.taps)
			first := make([]float64, 0, len(a.first))
			for _, s := range a.first {
				first = append(first, s)
			}
			r.FirstFinished, r.FirstSeconds = len(first), median(first)
			var ratios []float64
			for p, f := range a.first {
				if s, ok := a.second[p]; ok && f > 0 {
					ratios = append(ratios, s/f)
				}
			}
			r.Learning = median(ratios)
			out = append(out, r)
		}
	}
	return out, nil
}

// median returns the middle value of xs (the mean of the two middle ones
// for an even count), or 0 for none.
func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
