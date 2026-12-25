// Package rounds is the worker behind routines (#1405). Every minute it
// makes the rounds that came due, emails managers at once about reported
// emergencies, and about critical rounds that are late or out of range. Any
// number of machines may run it: the database lets each round and each alert
// happen once.
package rounds

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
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

// AlertRetry is the longest wait after an alert that reached nobody.
const AlertRetry = 5 * time.Minute

// Recipients lists a business's owners and admins and what they want.
type Recipients interface {
	Recipients(ctx context.Context, workspaceID int) ([]digest.Recipient, error)
}

// Worker makes rounds and sends alerts. Each machine has its own, and calls
// it from one goroutine.
type Worker struct {
	Repo    *repository.RoutineRepository
	People  Recipients
	Mail    mail.Mailer // nil or Disabled: rounds are made, nothing is sent
	BaseURL string
	Loc     *time.Location // for a business with no time zone of its own
	Now     func() time.Time

	SendLimit time.Duration // for one email; 0 means the SendLimit constant

	// All by workspace, and only in memory. Losing them in a restart loses
	// nothing that reached nobody: those claims were put back.
	retries map[int]retry   // summaries to send again
	resend  map[int][]retry // alerts that reached only some people
	hold    map[holdKey]hold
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
// business's problem never stops the others: every round is made before the
// first email goes out, and emergencies go before all other email.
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
	}
	if !w.canMail() {
		return made, nil
	}
	people := map[int][]digest.Recipient{}
	for _, step := range []struct {
		name string
		do   func(context.Context, repository.RoutineBusiness, []digest.Recipient) error
	}{{"emergency emails", w.reports}, {"emails to send again", w.sendAgain}, {"alerts", w.late}, {"summary", w.summary}} {
		for _, b := range list {
			if ctx.Err() != nil {
				return made, ctx.Err()
			}
			if _, ok := people[b.ID]; !ok {
				p, err := w.People.Recipients(ctx, b.ID)
				if err != nil {
					log.Printf("❌ routine recipients for workspace %d: %v", b.ID, err)
					continue
				}
				people[b.ID] = p
			}
			if err := step.do(ctx, b, people[b.ID]); err != nil {
				log.Printf("❌ routine %s for workspace %d: %v", step.name, b.ID, err)
			}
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

// late tells managers about critical rounds that are late or out of range.
func (w *Worker) late(ctx context.Context, b repository.RoutineBusiness, people []digest.Recipient) error {
	now := w.now()
	if now.Before(w.hold[holdKey{b.ID, false}].until) {
		return nil
	}
	list, err := w.Repo.ClaimAlerts(ctx, b.ID, now, AlertGap)
	if err != nil || len(list) == 0 {
		return err
	}
	if w.tell(ctx, holdKey{b.ID, false}, people, func(to string) mail.Message { return Compose(b.Name, to, w.BaseURL, list, w.location(b)) }) {
		return nil
	}
	// Even when ctx is what ended the sending, or the alert is lost.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return w.Repo.ReleaseAlerts(rctx, b.ID, ids(list))
}

// reports tells managers at once about an emergency somebody reported.
func (w *Worker) reports(ctx context.Context, b repository.RoutineBusiness, people []digest.Recipient) error {
	now, after := w.now(), time.Time{}
	if h := w.hold[holdKey{b.ID, true}]; now.Before(h.until) {
		after = h.failed // what failed waits; a new emergency does not
	}
	list, err := w.Repo.ClaimReports(ctx, b.ID, now, after)
	if err != nil || len(list) == 0 {
		return err
	}
	if w.tell(ctx, holdKey{b.ID, true}, people, func(to string) mail.Message { return ComposeReport(b.Name, to, w.BaseURL, list, w.location(b)) }) {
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

// holdKey is one business's emergencies, or its other alerts. One never
// waits for the other.
type holdKey struct {
	workspace int
	emergency bool
}

// hold is a wait after an email that reached nobody.
type hold struct {
	failed, until time.Time
	tries         int
}

// backoff is the wait after so many failed tries: 1, 2, then 5 minutes.
func backoff(tries int) time.Duration {
	switch tries {
	case 1:
		return time.Minute
	case 2:
		return 2 * time.Minute
	}
	return AlertRetry
}

// tell emails everyone who wants task emails. It returns false when it
// reached nobody: the caller puts the claim back, so any machine can try
// again, and this one waits a little longer each time. When only some
// emails failed, just those are kept and sent again.
func (w *Worker) tell(ctx context.Context, key holdKey, people []digest.Recipient, write func(to string) mail.Message) bool {
	var list []mail.Message
	for _, p := range people {
		if p.Prefs.Tasks {
			list = append(list, write(p.Email))
		}
	}
	started := w.now() // what is reported while this sends was not in it
	failed, unsure := w.send(ctx, key.workspace, "alert", list)
	now := w.now()
	if len(failed) > 0 && len(failed) == len(list) {
		if w.hold == nil {
			w.hold = map[holdKey]hold{}
		}
		h := w.hold[key]
		h.tries++
		h.failed, h.until = started, now.Add(backoff(h.tries))
		w.hold[key] = h
		return false
	}
	delete(w.hold, key)
	w.keepAlert(key.workspace, retry{mail: failed, tries: 1, emergency: key.emergency}, unsure, now)
	return true
}

// ResendMax is how often one failed email is tried, over about half an hour.
const ResendMax = 8

// SameReport is in the one more copy of an emergency email that may have
// arrived already.
const SameReport = "You may already have this. It is the same report, not a second one."

// keepAlert keeps what failed in r, to send again after a pause. unsure is
// what the mail server never answered for. An emergency among it goes out
// one more time: losing a fire is worse than one copy too many. Nothing else
// does, nor a second time (#1514).
func (w *Worker) keepAlert(ws int, r retry, unsure []mail.Message, now time.Time) {
	keep := func(r retry) {
		if w.resend == nil {
			w.resend = map[int][]retry{}
		}
		r.at = now.Add(backoff(r.tries))
		w.resend[ws] = append(w.resend[ws], r)
	}
	if len(r.mail) > 0 && r.tries < ResendMax {
		keep(r)
	}
	if len(unsure) == 0 || !r.emergency || r.second {
		return
	}
	for i := range unsure { // the subject stays, so mail apps group them
		unsure[i].Body = strings.Replace(unsure[i].Body, NotHelp, NotHelp+"\n\n"+SameReport, 1)
	}
	keep(retry{mail: unsure, tries: 1, emergency: true, second: true})
}

// sendAgain sends what keepAlert kept, to people who still want it.
func (w *Worker) sendAgain(ctx context.Context, b repository.RoutineBusiness, people []digest.Recipient) error {
	waiting, now := w.resend[b.ID], w.now()
	delete(w.resend, b.ID)
	for _, r := range waiting {
		if now.Before(r.at) {
			w.resend[b.ID] = append(w.resend[b.ID], r)
			continue
		}
		r.mail = slices.DeleteFunc(r.mail, func(m mail.Message) bool {
			return !slices.ContainsFunc(people, func(p digest.Recipient) bool { return p.Prefs.Tasks && p.Email == m.To })
		})
		failed, unsure := w.send(ctx, b.ID, "alert, again", r.mail)
		r.mail, r.tries = failed, r.tries+1
		w.keepAlert(b.ID, r, unsure, now)
	}
	return nil
}

// SendLimit is the longest one email may take, so a mail server that hangs
// does not hold up the other businesses.
const SendLimit = 20 * time.Second

// send sends messages side by side, a few at a time, and returns the ones
// that surely failed, and the ones that may have arrived.
func (w *Worker) send(ctx context.Context, ws int, what string, list []mail.Message) (failed, unsure []mail.Message) {
	limit := w.SendLimit
	if limit <= 0 {
		limit = SendLimit
	}
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	slot := make(chan struct{}, 5)
	for i, m := range list {
		wg.Add(1)
		slot <- struct{}{}
		go func() {
			defer func() { <-slot; wg.Done() }()
			ctx, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			if err := w.Mail.Send(ctx, m); err != nil {
				log.Printf("❌ routine %s in workspace %d: %v", what, ws, err)
				errs[i] = err
			}
		}()
	}
	wg.Wait()
	for i, m := range list {
		switch {
		case errors.Is(errs[i], mail.ErrUnconfirmed):
			unsure = append(unsure, m)
		case errs[i] != nil:
			failed = append(failed, m)
		}
	}
	return failed, unsure
}

// NotHelp opens every email that has an emergency in it. An email is never a call for help.
const NotHelp = "This is not a call for help. If anyone may be in danger, call 911 first, then the store."

// seriousness orders emergencies, the most serious first. A clerk who is
// alone and does not check in comes right after a person who needs a doctor.
func seriousness(r domain.Round) int {
	if r.Report == "" {
		return 2*slices.Index(routines.Emergencies, "medical") + 1
	}
	return 2 * slices.Index(routines.Emergencies, r.Event)
}

// ComposeReport writes the email about reported emergencies, the most
// serious first. It leaves out what the person wrote, which may be private:
// the link leads to it.
func ComposeReport(business, to, baseURL string, list []domain.Round, loc *time.Location) mail.Message {
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	business, baseURL = line(business), strings.TrimRight(baseURL, "/")
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b domain.Round) int { return seriousness(a) - seriousness(b) })
	// One report can start two routines, such as the store's own beside ours.
	list = slices.CompactFunc(list, func(a, b domain.Round) bool {
		return a.Report != "" && a.Event == b.Event && a.Report == b.Report && a.OccursAt.Equal(b.OccursAt)
	})
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nAt %s:\n\n", NotHelp, business)
	for _, r := range list {
		if r.Report == "" { // a clerk who is alone has not checked in
			fmt.Fprintf(&b, "- NO CHECK-IN from the night clerk. It was due %s. Call the store now. No answer: call 911.\n", r.DueAt.In(loc).Format("Jan 2, 3:04 PM"))
			continue
		}
		fmt.Fprintf(&b, "- %s, %s: %s/rounds/%d\n", line(r.Title), r.OccursAt.In(loc).Format("Jan 2, 3:04 PM"), baseURL, r.ID)
	}
	fmt.Fprintf(&b, "\nCall the store to see that everyone is safe.\n\nYou get this email because you're an owner or admin at %s. Turn task emails off: %s/notifications\n", business, baseURL)
	more := ""
	if n := len(list) - 1; n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	subject := fmt.Sprintf("%s: %s%s reported", business, line(list[0].Title), more)
	if list[0].Report == "" {
		subject = business + ": the night clerk has not checked in" + strings.Replace(more, " and", ", and", 1)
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
	if slices.ContainsFunc(list, domain.Round.Emergency) {
		fmt.Fprintf(&b, "%s\n\n", NotHelp)
	}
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
