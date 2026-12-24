package rounds

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
)

// SummaryHour is the local hour from which yesterday's summary goes out.
const SummaryHour = 7

// summary emails owners and admins the last business day, once.
func (w *Worker) summary(ctx context.Context, b repository.RoutineBusiness) error {
	loc, now := w.location(b), w.now()
	if !w.canMail() || now.In(loc).Hour() < SummaryHour {
		return nil
	}
	today := config.BusinessDate(now, loc)
	if !b.SummaryOn.UTC().Before(time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)) {
		return w.again(ctx, b.ID, now)
	}
	from, to := config.BusinessDayStart(today.AddDate(0, 0, -1), loc), config.BusinessDayStart(today, loc)
	list, err := w.Repo.DueOrDone(ctx, b.ID, from, to)
	if err != nil || len(list) == 0 {
		return err // nothing came due: nothing to say
	}
	people, err := w.People.Recipients(ctx, b.ID)
	if err != nil {
		return err
	}
	if ok, err := w.Repo.ClaimSummary(ctx, b.ID, today); err != nil || !ok {
		return err
	}
	var unsent []mail.Message
	for _, p := range people {
		if p.Prefs.Tasks {
			unsent = append(unsent, ComposeSummary(b.Name, p.Email, w.BaseURL, list, from.In(loc), to))
		}
	}
	w.keep(ctx, b.ID, unsent, now, 1)
	return nil
}

// retry is a summary the mail service refused.
type retry struct {
	mail  []mail.Message
	at    time.Time
	tries int
}

// RetryGap and RetryMax bound how a failed summary is sent again.
const (
	RetryGap = 15 * time.Minute
	RetryMax = 4
)

// keep sends messages and holds back only the ones that failed. They live
// in memory: a restart loses at most one day's email, never repeats one.
func (w *Worker) keep(ctx context.Context, ws int, list []mail.Message, now time.Time, try int) {
	var failed []mail.Message
	for _, m := range list {
		if err := w.Mail.Send(ctx, m); err != nil {
			log.Printf("❌ routine summary in workspace %d, try %d: %v", ws, try, err)
			failed = append(failed, m)
		}
	}
	delete(w.retries, ws)
	if len(failed) > 0 && try < RetryMax {
		if w.retries == nil {
			w.retries = map[int]retry{}
		}
		w.retries[ws] = retry{mail: failed, at: now.Add(RetryGap), tries: try}
	}
}

func (w *Worker) again(ctx context.Context, ws int, now time.Time) error {
	if r, ok := w.retries[ws]; ok && !now.Before(r.at) {
		w.keep(ctx, ws, r.mail, now, r.tries+1)
	}
	return nil
}

// ComposeSummary writes the day's email: what was done, and first what was
// not. It names no one, because a missed round belongs to the shift.
func ComposeSummary(business, to, baseURL string, list []domain.Round, day, end time.Time) mail.Message {
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	business, baseURL = line(business), strings.TrimRight(baseURL, "/")
	total, done, late, missed, open := 0, 0, 0, 0, 0
	var needed, bad, repairs []string
	at := func(t time.Time) string {
		t = t.In(day.Location())
		if t.Before(day) || !t.Before(end) {
			return t.Format("Jan 2, 3:04 PM")
		}
		return t.Format("3:04 PM")
	}
	for _, r := range list {
		if !r.DueAt.Before(day) && r.DueAt.Before(end) { // due that day
			total++
			switch {
			case r.Status == domain.RoundMissed:
				missed++
			case r.Status == domain.RoundOpen:
				open++
			case r.Late(end):
				late++
			default:
				done++
			}
			if r.Basis != "" && r.Basis != routines.BasisAdvice && (r.Status == domain.RoundMissed || r.Status == domain.RoundOpen) {
				needed = append(needed, line(r.Title)+", due "+at(r.DueAt))
			}
		}
		if r.DoneAt == nil || r.DoneAt.Before(day) || !r.DoneAt.Before(end) {
			continue
		}
		if r.OutOfRange {
			bad = append(bad, line(r.Title)+", "+at(*r.DoneAt))
		}
		if r.TaskID != 0 {
			repairs = append(repairs, line(r.Title))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s: %d of %d rounds that fell due were done, %d of them late. %d missed and %d still open.\n",
		business, day.Format("Monday, January 2"), done+late, total, late, missed, open)
	part := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s (%d)\n", title, len(items))
		for i, s := range items {
			if i == 10 {
				fmt.Fprintf(&b, "- and %d more\n", len(items)-10)
				break
			}
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	part("Not done, and needed for a rule or for safety", needed)
	part("Outside a limit, or could not be checked", bad)
	part("Repairs asked for", repairs)
	if end.In(day.Location()).Weekday() == time.Monday { // the week that ended on Sunday
		fmt.Fprintf(&b, "\nYour last seven days are ready, with what got better, what it took and what is not solved: %s/routines/week\n", baseURL)
	}
	fmt.Fprintf(&b, "\nSee the last 24 hours: %s/routines/report?range=day\n\nYou get this email because you're an owner or admin at %s. Turn task emails off: %s/notifications\n", baseURL, business, baseURL)
	if total == 0 {
		return mail.Message{To: to, Subject: fmt.Sprintf("%s: rounds on %s", business, day.Format("Jan 2")), Body: b.String()}
	}
	return mail.Message{To: to, Subject: fmt.Sprintf("%s: %d of %d rounds done on %s", business, done+late, total, day.Format("Jan 2")), Body: b.String()}
}
