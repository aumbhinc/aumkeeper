// Package digest emails owners and admins a short daily summary of what
// needs their attention (#63): overdue tasks, products to restock and
// overdue invoices. It only sends when there is something to act on, each
// person can turn each part off, and every person gets at most one digest
// a day, even with several app machines.
package digest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/mail"
)

// SendHour is the local hour from which the day's digest goes out.
const SendHour = 7

// MaxItems is how many items each part lists before "and N more".
const MaxItems = 5

// Item is one thing to act on.
type Item struct {
	Title  string // "Open the store"
	Detail string // "Ana · due Dec 6"
}

// Part is one kind of thing to act on.
type Part struct {
	Count int    // total, which may exceed len(Items)
	Items []Item // the first few, most urgent first
	Total string // optional money total, e.g. "$1,240.00 overdue"
}

// Workspace is one business's summary for the day.
type Workspace struct {
	ID       int
	Business string
	Today    time.Time // the date there (date-only), from Clock
	Currency string    // the business's ISO code
	Tasks    Part      // overdue tasks
	Stock    Part      // out of stock or at reorder level
	Invoices Part      // unpaid and past due
}

// Prefs is which parts one person wants. The zero value wants nothing;
// AllOn wants everything.
type Prefs struct{ Tasks, Stock, Invoices bool }

// AllOn is the default for someone who never changed their settings.
var AllOn = Prefs{Tasks: true, Stock: true, Invoices: true}

// Off reports whether every part is turned off.
func (p Prefs) Off() bool { return !p.Tasks && !p.Stock && !p.Invoices }

// Recipient is an owner or admin of a workspace.
type Recipient struct {
	UserID int
	Email  string
	Prefs  Prefs
}

// Clock says what day it is (a date-only value) in the named time zone, and
// whether it is SendHour or later there. A business with no zone of its own
// passes "".
type Clock func(zone string) (today time.Time, send bool)

// Store reads the day's summaries and records sends.
type Store interface {
	// Due lists businesses where it is time to send and there is something
	// to act on today, each by its own clock.
	Due(ctx context.Context, clock Clock) ([]Workspace, error)
	// Recipients lists a workspace's owners and admins with their prefs.
	Recipients(ctx context.Context, workspaceID int) ([]Recipient, error)
	// Claim records that userID's digest for workspaceID on day is being
	// sent; false if it already was (by this or another machine).
	Claim(ctx context.Context, workspaceID, userID int, day time.Time) (bool, error)
	// Release forgets a claim whose send failed, so it's retried.
	Release(ctx context.Context, workspaceID, userID int, day time.Time) error
}

// Sender sends the daily digests.
type Sender struct {
	Store   Store
	Mail    mail.Mailer
	BaseURL string
	Loc     *time.Location // for a business with no time zone of its own
	Now     func() time.Time
}

// Ready reports whether digests can go out.
func (s *Sender) Ready() bool {
	if s == nil || s.Store == nil || s.Mail == nil || strings.TrimSpace(s.BaseURL) == "" {
		return false
	}
	_, off := s.Mail.(mail.Disabled)
	return !off
}

// RunOnce sends today's digests that haven't gone out yet and returns how
// many were sent. A business gets nothing before SendHour, its own time.
func (s *Sender) RunOnce(ctx context.Context) (int, error) {
	if !s.Ready() {
		return 0, nil
	}
	due, err := s.Store.Due(ctx, s.clock(s.now()))
	if err != nil {
		return 0, fmt.Errorf("digest: %w", err)
	}
	sent := 0
	for _, ws := range due {
		if ctx.Err() != nil {
			break // stopping: the next run takes the rest
		}
		people, err := s.Store.Recipients(ctx, ws.ID)
		if err != nil {
			log.Printf("❌ digest recipients for workspace %d: %v", ws.ID, err)
			continue
		}
		for _, p := range people {
			// Once ctx ends nothing more is claimed, and the digest already
			// claimed is still sent or released (#1514).
			if ctx.Err() != nil {
				break
			}
			msg, ok := Compose(ws, p, s.BaseURL, ws.Today)
			if !ok {
				continue // nothing this person wants to hear about
			}
			claimCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
			claimed, err := s.Store.Claim(claimCtx, ws.ID, p.UserID, ws.Today)
			cancel()
			if err != nil {
				return sent, fmt.Errorf("digest claim: %w", err)
			}
			if !claimed {
				continue
			}
			sendCtx, cancel := mail.Finish(ctx, mail.ScheduledSendTimeout)
			err = s.Mail.Send(sendCtx, msg)
			cancel()
			if err != nil {
				log.Printf("❌ digest for user %d in workspace %d: %v", p.UserID, ws.ID, err)
				if errors.Is(err, mail.ErrUnconfirmed) {
					continue // it may have gone out: never send it twice
				}
				releaseCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
				rerr := s.Store.Release(releaseCtx, ws.ID, p.UserID, ws.Today)
				cancel()
				if rerr != nil {
					log.Printf("❌ digest release: %v", rerr)
				}
				continue
			}
			sent++
		}
	}
	return sent, nil
}

// Run calls RunOnce after first, then every interval, until ctx ends.
func (s *Sender) Run(ctx context.Context, first, interval time.Duration) {
	if !s.Ready() {
		log.Println("⚠️ Daily digests are off: set SMTP_HOST and BASE_URL")
		return
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if n, err := s.RunOnce(runCtx); err != nil {
			log.Printf("❌ daily digest: %v", err)
		} else if n > 0 {
			log.Printf("📧 sent %d daily digests", n)
		}
		cancel()
		timer.Reset(interval)
	}
}

// Compose writes p's digest for ws, keeping only the parts p wants. It
// returns false when there is nothing left to send.
func Compose(ws Workspace, p Recipient, baseURL string, today time.Time) (mail.Message, bool) {
	base := strings.TrimRight(baseURL, "/")
	type part struct {
		on          bool
		p           Part
		one, many   string // "overdue task", "overdue tasks"
		heading     string
		link, label string
	}
	parts := []part{
		{p.Prefs.Tasks, ws.Tasks, "overdue task", "overdue tasks", "Overdue tasks", "/tasks", "See all tasks"},
		{p.Prefs.Stock, ws.Stock, "product to restock", "products to restock", "Running low", "/products?show=restock", "See products to restock"},
		{p.Prefs.Invoices, ws.Invoices, "overdue invoice", "overdue invoices", "Overdue invoices", "/invoices", "See invoices"},
	}

	var counts []string
	var b strings.Builder
	business := oneLine(ws.Business, 80)
	if business == "" {
		business = "Your business"
	}
	fmt.Fprintf(&b, "Good morning. Here's what needs attention at %s today, %s.\n", business, today.Format("Monday, January 2"))
	for _, x := range parts {
		if !x.on || x.p.Count <= 0 {
			continue
		}
		noun := x.many
		if x.p.Count == 1 {
			noun = x.one
		}
		counts = append(counts, fmt.Sprintf("%d %s", x.p.Count, noun))
		fmt.Fprintf(&b, "\n%s (%d)", x.heading, x.p.Count)
		if x.p.Total != "" {
			fmt.Fprintf(&b, " · %s", x.p.Total)
		}
		b.WriteString("\n")
		for i, it := range x.p.Items {
			if i == MaxItems {
				break
			}
			fmt.Fprintf(&b, "- %s", oneLine(it.Title, 120))
			if d := oneLine(it.Detail, 120); d != "" {
				fmt.Fprintf(&b, " (%s)", d)
			}
			b.WriteString("\n")
		}
		if more := x.p.Count - min(len(x.p.Items), MaxItems); more > 0 {
			fmt.Fprintf(&b, "- and %d more\n", more)
		}
		fmt.Fprintf(&b, "%s: %s%s\n", x.label, base, x.link)
	}
	if len(counts) == 0 {
		return mail.Message{}, false
	}
	fmt.Fprintf(&b, "\nYou get this email because you're an owner or admin at %s.\nChoose what it includes, or turn it off: %s/notifications\n", business, base)
	return mail.Message{
		To:      p.Email,
		Subject: business + ": " + joinCounts(counts),
		Body:    b.String(),
	}, true
}

// joinCounts is "a", "a and b" or "a, b and c".
func joinCounts(c []string) string {
	switch len(c) {
	case 1:
		return c[0]
	case 2:
		return c[0] + " and " + c[1]
	}
	return strings.Join(c[:len(c)-1], ", ") + " and " + c[len(c)-1]
}

func (s *Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// clock reads now in each business's own time zone, or in Loc when it has
// none: 7am and "overdue" mean the owner's morning, not the server's.
func (s *Sender) clock(now time.Time) Clock {
	return func(zone string) (time.Time, bool) {
		loc := s.loc()
		if own, err := config.ParseBusinessLocation(zone); err == nil {
			loc = own
		}
		return config.BusinessDate(now, loc), now.In(loc).Hour() >= SendHour
	}
}

func (s *Sender) loc() *time.Location {
	if s.Loc != nil {
		return s.Loc
	}
	return time.UTC
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	return s
}
