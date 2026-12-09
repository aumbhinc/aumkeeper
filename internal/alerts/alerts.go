// Package alerts tells AumKeeper's own team about server errors by email:
// panics and 5xx responses, throttled so an outage sends a handful of
// emails, not thousands.
package alerts

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/mail"
)

// Reporter emails alerts to a fixed list of addresses. The zero value and
// a nil *Reporter only log.
type Reporter struct {
	mailer mail.Mailer
	to     []string
	app    string // shown in subjects, e.g. "aumkeeper.com"

	// Each distinct alert is emailed at most once per Every; at most
	// MaxPerHour alert emails are sent in total.
	Every      time.Duration
	MaxPerHour int

	now  func() time.Time
	send func(func()) // runs delivery; async in production, inline in tests

	mu         sync.Mutex
	last       map[string]time.Time
	suppressed map[string]int
	hourStart  time.Time
	hourSent   int
}

// New returns a Reporter that emails to (blank entries are ignored).
func New(m mail.Mailer, to []string, app string) *Reporter {
	var clean []string
	for _, a := range to {
		if a = strings.TrimSpace(a); a != "" {
			clean = append(clean, a)
		}
	}
	return &Reporter{
		mailer: m, to: clean, app: app,
		Every: 10 * time.Minute, MaxPerHour: 10,
		now:        time.Now,
		send:       func(f func()) { go f() },
		last:       map[string]time.Time{},
		suppressed: map[string]int{},
	}
}

// Enabled reports whether alerts go anywhere besides the log.
func (r *Reporter) Enabled() bool {
	if r == nil || r.mailer == nil || len(r.to) == 0 {
		return false
	}
	_, disabled := r.mailer.(mail.Disabled)
	return !disabled
}

// Report logs an alert and, unless throttled, emails it. key groups
// repeats of the same problem; summary is the subject; detail the body.
func (r *Reporter) Report(key, summary, detail string) {
	log.Printf("🚨 alert: %s", summary)
	if !r.Enabled() {
		return
	}
	r.mu.Lock()
	now := r.now()
	if last, ok := r.last[key]; ok && now.Sub(last) < r.Every {
		r.suppressed[key]++
		r.mu.Unlock()
		return
	}
	if now.Sub(r.hourStart) >= time.Hour {
		r.hourStart, r.hourSent = now, 0
	}
	if r.hourSent >= r.MaxPerHour {
		r.suppressed[key]++
		r.mu.Unlock()
		return
	}
	r.hourSent++
	r.last[key] = now
	repeats := r.suppressed[key]
	delete(r.suppressed, key)
	r.mu.Unlock()

	body := detail
	if repeats > 0 {
		body = fmt.Sprintf("Also happened %d more time(s) since the last email.\n\n%s", repeats, body)
	}
	body += fmt.Sprintf("\n\nTime: %s\n", now.UTC().Format(time.RFC3339))
	r.deliver(fmt.Sprintf("[%s alert] %s", r.app, summary), body)
}

// SendTest emails a test alert right away, bypassing throttling, and
// returns the first delivery error.
func (r *Reporter) SendTest(ctx context.Context) error {
	if !r.Enabled() {
		return fmt.Errorf("alerts are not configured: set ALERT_EMAILS (or ADMIN_EMAILS) and SMTP_HOST")
	}
	subject := fmt.Sprintf("[%s alert] Test alert", r.app)
	body := "This is a test of AumKeeper's error alerts. If you got this, alerts reach you.\n"
	for _, to := range r.to {
		if err := r.mailer.Send(ctx, mail.Message{To: to, Subject: subject, Body: body}); err != nil {
			return fmt.Errorf("send to %s: %w", to, err)
		}
	}
	return nil
}

func (r *Reporter) deliver(subject, body string) {
	to := append([]string(nil), r.to...)
	r.send(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, addr := range to {
			if err := r.mailer.Send(ctx, mail.Message{To: addr, Subject: subject, Body: body}); err != nil {
				log.Printf("❌ alert email to %s failed: %v", addr, err)
			}
		}
	})
}

// Middleware recovers panics (answering 500) and reports panics and every
// 5xx response. Paths are grouped with numbers replaced, so /orders/12 and
// /orders/13 count as one problem.
func Middleware(r *Reporter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p) // deliberate abort; let net/http handle it
				}
				stack := debug.Stack()
				log.Printf("❌ panic serving %s %s: %v\n%s", req.Method, req.URL.Path, p, stack)
				if !sw.wrote {
					http.Error(sw, "Something went wrong on our side. Please try again.", http.StatusInternalServerError)
				}
				route := req.Method + " " + Route(req.URL.Path)
				r.Report("panic "+route, "Panic on "+route,
					fmt.Sprintf("%s %s%s\n\npanic: %v\n\n%s", req.Method, req.URL.Path, idLine(req), p, stack))
				return
			}
			if sw.status >= 500 && !quietPaths[req.URL.Path] {
				route := req.Method + " " + Route(req.URL.Path)
				r.Report(fmt.Sprintf("%d %s", sw.status, route),
					fmt.Sprintf("%d on %s", sw.status, route),
					fmt.Sprintf("%s %s answered %d %s.%s\n\nCheck the app logs (fly logs) around this time for the cause.",
						req.Method, req.URL.Path, sw.status, http.StatusText(sw.status), idLine(req)))
			}
		}()
		next.ServeHTTP(sw, req)
	})
}

// quietPaths answer 5xx on purpose for monitors (the uptime monitor does
// the alerting for those), so they never send error emails.
var quietPaths = map[string]bool{"/healthz": true, "/readyz": true}

// idLine is "\nRequest ID: …" when the request has one, so the alert can
// be matched to its log lines.
func idLine(req *http.Request) string {
	if id := httpsec.RequestIDFrom(req.Context()); id != "" {
		return "\nRequest ID: " + id + " (search the logs for id=" + id + ")"
	}
	return ""
}

var numbers = regexp.MustCompile(`/\d+`)

// Route groups a path for alerting: /orders/12/edit -> /orders/{n}/edit.
func Route(path string) string { return numbers.ReplaceAllString(path, "/{n}") }

// statusWriter remembers the response status.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush and deadlines.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Recipients returns ALERT_EMAILS if set, otherwise ADMIN_EMAILS, as a
// sorted, de-duplicated list. Pass the raw comma-separated values.
func Recipients(alertEmails, adminEmails string) []string {
	raw := alertEmails
	if strings.TrimSpace(raw) == "" {
		raw = adminEmails
	}
	seen := map[string]bool{}
	var out []string
	for _, a := range strings.Split(raw, ",") {
		a = strings.ToLower(strings.TrimSpace(a))
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return out
}
