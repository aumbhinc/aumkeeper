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
	from, to := config.BusinessDayStart(today.AddDate(0, 0, -1), loc), config.BusinessDayStart(today, loc)
	list, err := w.Repo.Between(ctx, b.ID, from, to)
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
	sent, wanted := 0, 0
	for _, p := range people {
		if !p.Prefs.Tasks {
			continue
		}
		wanted++
		if err := w.Mail.Send(ctx, ComposeSummary(b.Name, p.Email, w.BaseURL, list, from.In(loc), now)); err != nil {
			log.Printf("❌ routine summary to user %d in workspace %d: %v", p.UserID, b.ID, err)
			continue
		}
		sent++
	}
	if sent == 0 && wanted > 0 {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return w.Repo.ReleaseSummary(rctx, b.ID, today)
	}
	return nil
}

// ComposeSummary writes the day's email: what was done, and first what was
// not. It names no one, because a missed round belongs to the shift.
func ComposeSummary(business, to, baseURL string, list []domain.Round, day, now time.Time) mail.Message {
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	business, baseURL = line(business), strings.TrimRight(baseURL, "/")
	done, late, missed, open := 0, 0, 0, 0
	var needed, bad, repairs []string
	for _, r := range list {
		switch {
		case r.Status == domain.RoundMissed:
			missed++
		case r.Status == domain.RoundOpen:
			open++
		case r.Late(now):
			late++
		default:
			done++
		}
		required := r.Basis != "" && r.Basis != "advice"
		if required && (r.Status == domain.RoundMissed || r.Status == domain.RoundOpen) {
			needed = append(needed, line(r.Title)+", due "+r.DueAt.In(day.Location()).Format("3:04 PM"))
		}
		if r.OutOfRange {
			bad = append(bad, line(r.Title)+", "+r.OccursAt.In(day.Location()).Format("3:04 PM"))
		}
		if r.TaskID != 0 {
			repairs = append(repairs, line(r.Title))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s: %d of %d rounds done, %d of them late. %d missed and %d still open.\n",
		business, day.Format("Monday, January 2"), done+late, len(list), late, missed, open)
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
	fmt.Fprintf(&b, "\nSee the day: %s/routines/report?range=day\n\nYou get this email because you're an owner or admin at %s. Turn task emails off: %s/notifications\n", baseURL, business, baseURL)
	return mail.Message{To: to, Subject: fmt.Sprintf("%s: %d of %d rounds done on %s", business, done+late, len(list), day.Format("Jan 2")), Body: b.String()}
}
