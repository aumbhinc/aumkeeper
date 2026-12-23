// Package rounds is the worker behind routines (#1405). Every minute it
// makes the rounds that came due and emails managers about critical ones
// that are late or out of range. Any number of machines may run it: the
// database lets each round and each alert happen once.
package rounds

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
)

// AlertGap is the shortest time between two emails to one business.
const AlertGap = time.Hour

// AlertRetry is the wait after an alert that reached nobody.
const AlertRetry = 5 * time.Minute

// Recipients lists a business's owners and admins and what they want.
type Recipients interface {
	Recipients(ctx context.Context, workspaceID int) ([]digest.Recipient, error)
}

// Worker makes rounds and sends alerts.
type Worker struct {
	Repo    *repository.RoutineRepository
	People  Recipients
	Mail    mail.Mailer // nil or Disabled: rounds are made, nothing is sent
	BaseURL string
	Loc     *time.Location // for a business with no time zone of its own
	Now     func() time.Time

	retries map[int]retry     // summaries to send again, by workspace
	hold    map[int]time.Time // no alerts before this, after a failure
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Run works every interval until ctx ends.
func (w *Worker) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if _, err := w.RunOnce(runCtx); err != nil && ctx.Err() == nil {
			log.Printf("❌ routines: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce makes what is due and returns how many rounds were made. One
// business's problem never stops the others.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	list, err := w.Repo.Businesses(ctx)
	if err != nil {
		return 0, err
	}
	made := 0
	for _, b := range list {
		if ctx.Err() != nil {
			return made, ctx.Err()
		}
		n, err := w.make(ctx, b)
		made += n
		if err != nil {
			log.Printf("❌ routines for workspace %d: %v", b.ID, err)
		}
		if err := w.alert(ctx, b); err != nil {
			log.Printf("❌ routine alerts for workspace %d: %v", b.ID, err)
		}
		if err := w.summary(ctx, b); err != nil {
			log.Printf("❌ routine summary for workspace %d: %v", b.ID, err)
		}
	}
	return made, nil
}

func (w *Worker) location(b repository.RoutineBusiness) *time.Location {
	return config.BusinessLocation(config.WithBusinessLocation(context.Background(), b.TimeZone), w.Loc)
}

func (w *Worker) make(ctx context.Context, b repository.RoutineBusiness) (int, error) {
	set, err := w.Repo.Settings(ctx, b.ID)
	if err != nil {
		return 0, err
	}
	all, err := w.Repo.List(ctx, b.ID)
	if err != nil {
		return 0, err
	}
	loc, now, made := w.location(b), w.now(), 0
	for _, r := range all {
		if r.Status != domain.RoutineActive {
			continue
		}
		c, err := routines.ParseCadence(r.Cadence)
		if err != nil {
			log.Printf("❌ routine %d: %v", r.ID, err)
			continue
		}
		at, ok := c.Latest(r.MadeUntil, now, loc, set)
		if !ok {
			continue
		}
		if !at.Add(r.Due()).After(now) {
			// It came and went while nobody could have seen it.
			if err := w.Repo.PassOver(ctx, r.ID, at); err != nil {
				return made, err
			}
			continue
		}
		ok, err = w.Repo.Make(ctx, r, at)
		if err != nil {
			return made, err
		}
		if ok {
			made++
		}
	}
	return made, nil
}

// canMail reports whether emails can go out.
func (w *Worker) canMail() bool {
	if w.Mail == nil || w.People == nil || strings.TrimSpace(w.BaseURL) == "" {
		return false
	}
	_, off := w.Mail.(mail.Disabled)
	return !off
}

func (w *Worker) alert(ctx context.Context, b repository.RoutineBusiness) error {
	if !w.canMail() || w.now().Before(w.hold[b.ID]) {
		return nil
	}
	people, err := w.People.Recipients(ctx, b.ID)
	if err != nil {
		return err
	}
	if err := w.reports(ctx, b, people); err != nil {
		return err
	}
	list, err := w.Repo.ClaimAlerts(ctx, b.ID, w.now(), AlertGap)
	if err != nil || len(list) == 0 {
		return err
	}
	if w.tell(ctx, b, people, func(to string) mail.Message { return Compose(b.Name, to, w.BaseURL, list, w.location(b)) }) {
		return nil
	}
	// Even when ctx is what ended the sending, or the alert is lost.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return w.Repo.ReleaseAlerts(rctx, b.ID, ids(list))
}

// reports tells managers at once about a critical event somebody reported.
func (w *Worker) reports(ctx context.Context, b repository.RoutineBusiness, people []digest.Recipient) error {
	list, err := w.Repo.ClaimReports(ctx, b.ID, w.now())
	if err != nil || len(list) == 0 {
		return err
	}
	if w.tell(ctx, b, people, func(to string) mail.Message { return ComposeReport(b.Name, to, w.BaseURL, list, w.location(b)) }) {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return w.Repo.ReleaseReports(rctx, b.ID, ids(list))
}

func ids(list []domain.Round) []int {
	out := make([]int, len(list))
	for i, r := range list {
		out[i] = r.ID
	}
	return out
}

// tell emails everyone who wants task emails. It returns false when it
// reached nobody, and then holds this business's alerts back for a while: a
// mail service that is down is not helped by a try every minute.
func (w *Worker) tell(ctx context.Context, b repository.RoutineBusiness, people []digest.Recipient, write func(to string) mail.Message) bool {
	sent, wanted := 0, 0
	for _, p := range people {
		if !p.Prefs.Tasks {
			continue
		}
		wanted++
		if err := w.Mail.Send(ctx, write(p.Email)); err != nil {
			log.Printf("❌ routine alert to user %d in workspace %d: %v", p.UserID, b.ID, err)
			continue
		}
		sent++
	}
	if sent > 0 || wanted == 0 {
		return true
	}
	if w.hold == nil {
		w.hold = map[int]time.Time{}
	}
	w.hold[b.ID] = w.now().Add(AlertRetry)
	return false
}

// ComposeReport writes the email about reported events. It leaves out what
// the person wrote, which may be private: the link leads to it.
func ComposeReport(business, to, baseURL string, list []domain.Round, loc *time.Location) mail.Message {
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	business, baseURL = line(business), strings.TrimRight(baseURL, "/")
	var b strings.Builder
	fmt.Fprintf(&b, "At %s:\n\n", business)
	missed := 0
	for _, r := range list {
		if r.Report == "" { // a clerk who is alone has not checked in
			missed++
			fmt.Fprintf(&b, "- NO CHECK-IN from the night clerk. It was due %s. Call the store now. No answer: call 911.\n", r.DueAt.In(loc).Format("Jan 2, 3:04 PM"))
			continue
		}
		fmt.Fprintf(&b, "- %s, %s: %s/rounds/%d\n", line(r.Title), r.OccursAt.In(loc).Format("Jan 2, 3:04 PM"), baseURL, r.ID)
	}
	fmt.Fprintf(&b, "\nCall the store to see that everyone is safe.\n\nYou get this email because you're an owner or admin at %s. Turn task emails off: %s/notifications\n", business, baseURL)
	subject := fmt.Sprintf("%s: %s reported", business, line(list[0].Title))
	if missed > 0 {
		subject = business + ": the night clerk has not checked in"
	}
	return mail.Message{To: to, Subject: subject, Body: b.String()}
}

// Compose writes the alert. It says what is known: late or out of range.
func Compose(business, to, baseURL string, list []domain.Round, loc *time.Location) mail.Message {
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	business = line(business)
	noun := "critical checks need"
	if len(list) == 1 {
		noun = "critical check needs"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s attention at %s.\n\n", len(list), noun, business)
	for i, r := range list {
		if i == 15 {
			fmt.Fprintf(&b, "- and %d more\n", len(list)-15)
			break
		}
		fmt.Fprintf(&b, "- %s: ", line(r.Title))
		if !r.OutOfRange {
			fmt.Fprintf(&b, "not done, was due %s\n", r.DueAt.In(loc).Format("Jan 2, 3:04 PM"))
			continue
		}
		var out []string
		for _, x := range r.Readings {
			switch {
			case x.Why != "":
				out = append(out, line(x.Label)+": not possible, "+line(x.Why))
			case x.Out && x.Value != nil:
				out = append(out, fmt.Sprintf("%s %g, outside its limit", line(x.Label), *x.Value))
			}
		}
		fmt.Fprintf(&b, "%s. By %s\n", strings.Join(out, "; "), line(r.DoneByName))
	}
	fmt.Fprintf(&b, "\nSee them: %s/routines/report\n\nYou get this email because you're an owner or admin at %s. Turn task emails off: %s/notifications\n",
		strings.TrimRight(baseURL, "/"), business, strings.TrimRight(baseURL, "/"))
	return mail.Message{To: to, Subject: fmt.Sprintf("%s: %d %s attention", business, len(list), noun), Body: b.String()}
}
