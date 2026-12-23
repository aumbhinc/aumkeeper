// Package smoke checks a running AumKeeper after a deploy (#613): the app
// can reach Postgres, the public pages render, the sign-in form is there,
// and a signed-in page opens for a real session. The deploy workflow runs
// it through cmd/deploycheck and rolls back when it fails.
package smoke

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SessionCookie is the app's signed-in session cookie. It matches
// handlers.SessionCookie; this package does not import the handlers so the
// deploy tool stays small.
const SessionCookie = "aumkeeper_session"

// Check is one page the smoke test loads.
type Check struct {
	Name string
	Path string
	// Want must appear in the response body (unless empty).
	Want string
	// WantStatus is the status the page must answer with; 0 means 200.
	WantStatus int
	// SignedIn sends the session cookie.
	SignedIn bool
	// Admin checks use the admin smoke account's session (Runner.AdminSession)
	// instead: a page only AumKeeper staff (ADMIN_EMAILS) can open.
	Admin bool
	// OwnerCanHide marks a merchant's own page, which its owner may switch
	// off at any moment, during a deploy too. A 404 then proves nothing
	// about the release, so it asks for a person instead of a rollback.
	OwnerCanHide bool
}

// Public are the checks that need no account.
var Public = []Check{
	{Name: "readiness (app and Postgres)", Path: "/readyz", Want: "ok"},
	{Name: "home page", Path: "/", Want: "AumKeeper"},
	// Sign-in is passwordless: the form posts an email to /auth/start. The
	// smoke test does not submit it, so a deploy never sends email.
	{Name: "sign-in form", Path: "/", Want: `action="/auth/start"`},
	{Name: "features page", Path: "/features/orders", Want: "AumKeeper"},
	// "admin" is a reserved store address (storefronts CHECK constraint), so
	// no store can ever exist there: the shop routes must answer 404, never
	// another store's page or an error (#1198).
	{Name: "unknown store is not found", Path: "/shop/admin", WantStatus: http.StatusNotFound},
}

// Storefront is the check for one live store, named by the repository
// variable SMOKE_STORE_SLUG (#1198). A signed-out customer must get the
// store's page, marked by StoreMarker on its main element. The marker
// renders whatever sections the owner hides in Store Studio (the search form
// can be hidden, so it is no proof), and the not-found page never shows it.
// A release that breaks public stores (a query error, a template error)
// fails it and is rolled back. A 404 doesn't: see OwnerCanHide.
func Storefront(slug string) Check {
	return Check{Name: "live store page", Path: "/shop/" + slug, Want: StoreMarker(slug), OwnerCanHide: true}
}

// StoreMarker is the attribute storefront.html puts on a store page's main
// element.
func StoreMarker(slug string) string {
	return `data-aum-store="` + slug + `"`
}

// SignedIn are the read-only pages opened with the smoke account's session,
// an ordinary merchant. The sign-out button only renders for a signed-in
// user. The staff page must answer 404 to that account: it proves the
// merchant identity is not staff, and a release that lets a non-staff user
// open a staff page fails the check and is rolled back.
var SignedIn = []Check{
	{Name: "signed-in dashboard", Path: "/dashboard", Want: `action="/auth/logout"`, SignedIn: true},
	{Name: "signed-in merchant kept out of admin prospects", Path: "/admin/prospects", WantStatus: http.StatusNotFound, SignedIn: true},
}

// AdminSignedIn is the read-only staff page opened with the admin smoke
// account's session. A session that is valid but not an admin gets a 404
// and fails the check, so a release that loses admin access is rolled back.
var AdminSignedIn = []Check{
	{Name: "signed-in admin prospects", Path: "/admin/prospects", Want: "<h1>Unclaimed businesses</h1>", SignedIn: true, Admin: true},
}

// ErrSessionRejected means the app sent a signed-in check to sign in: the
// session expired or the app stopped accepting sessions.
var ErrSessionRejected = errors.New("the session was not accepted (sent to sign in)")

// Result is the outcome of one check.
type Result struct {
	Check    Check
	Status   int
	Err      error // nil when the check passed
	Attempts int
	Elapsed  time.Duration
}

// Runner runs checks against one origin.
type Runner struct {
	// BaseURL is the origin, e.g. "https://aumkeeper.com".
	BaseURL string
	// Session is the aumkeeper_session cookie value for signed-in checks.
	Session string
	// AdminSession is the same cookie for the admin smoke account, used by
	// Admin checks only.
	AdminSession string
	// Client defaults to one that never follows redirects, so the session
	// cookie only ever goes to BaseURL.
	Client *http.Client
	// Attempts per check (default 3), Delay between them (default 5s):
	// a just-started machine may need a moment to reach Postgres.
	Attempts int
	Delay    time.Duration
}

// NewClient returns an HTTP client that does not follow redirects.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Run runs every check and returns one result each. Signed-in checks need
// a Session; Run returns an error instead of running them without one.
func (r *Runner) Run(ctx context.Context, checks []Check) ([]Result, error) {
	base, err := url.Parse(strings.TrimRight(r.BaseURL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("base URL %q is not an absolute URL", r.BaseURL)
	}
	client := r.Client
	if client == nil {
		client = NewClient(15 * time.Second)
	}
	attempts := r.Attempts
	if attempts < 1 {
		attempts = 3
	}
	delay := r.Delay
	if delay <= 0 {
		delay = 5 * time.Second
	}
	results := make([]Result, 0, len(checks))
	for _, c := range checks {
		if c.Admin && r.AdminSession == "" {
			return nil, fmt.Errorf("%s needs an admin session", c.Name)
		}
		if c.SignedIn && !c.Admin && r.Session == "" {
			return nil, fmt.Errorf("%s needs a session", c.Name)
		}
		res := Result{Check: c}
		start := time.Now()
		for res.Attempts < attempts {
			if res.Attempts > 0 {
				select {
				case <-ctx.Done():
					res.Err = ctx.Err()
				case <-time.After(delay):
				}
				if ctx.Err() != nil {
					break
				}
			}
			res.Attempts++
			res.Status, res.Err = r.once(ctx, client, base.String()+c.Path, c)
			if res.Err == nil || errors.Is(res.Err, ErrSessionRejected) {
				break
			}
		}
		res.Elapsed = time.Since(start)
		results = append(results, res)
	}
	return results, nil
}

func (r *Runner) once(ctx context.Context, client *http.Client, target string, c Check) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "AumKeeper-deploy-smoke/1")
	req.Header.Set("Accept", "text/html")
	if c.SignedIn {
		value := r.Session
		if c.Admin {
			value = r.AdminSession
		}
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: value})
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("reading body: %w", err)
	}
	if c.SignedIn && isRedirect(resp.StatusCode) {
		if loc, _ := url.Parse(resp.Header.Get("Location")); loc != nil && loc.Path == "/" && loc.Query().Get("err") == "signin" {
			return resp.StatusCode, ErrSessionRejected
		}
	}
	want := c.WantStatus
	if want == 0 {
		want = http.StatusOK
	}
	if resp.StatusCode != want {
		if loc := resp.Header.Get("Location"); loc != "" {
			return resp.StatusCode, fmt.Errorf("status %d (redirect to %s), want %d", resp.StatusCode, loc, want)
		}
		return resp.StatusCode, fmt.Errorf("status %d, want %d", resp.StatusCode, want)
	}
	if c.Want != "" && !strings.Contains(string(body), c.Want) {
		return resp.StatusCode, fmt.Errorf("page does not contain %q", c.Want)
	}
	return resp.StatusCode, nil
}

func isRedirect(code int) bool { return code >= 300 && code < 400 }

// SplitHidden takes out the results that only say a merchant's page is not
// public (a 404 on an OwnerCanHide check). Every other failure stays.
func SplitHidden(results []Result) (rest, hidden []Result) {
	for _, res := range results {
		if res.Err != nil && res.Check.OwnerCanHide && res.Status == http.StatusNotFound {
			hidden = append(hidden, res)
		} else {
			rest = append(rest, res)
		}
	}
	return rest, hidden
}

// Failed reports whether any result failed.
func Failed(results []Result) bool {
	for _, res := range results {
		if res.Err != nil {
			return true
		}
	}
	return false
}

// Report writes one line per check, e.g. "PASS home page (GET /) 200 in 120ms".
// It never prints a session.
func Report(w io.Writer, results []Result) {
	for _, res := range results {
		verdict := "PASS"
		if res.Err != nil {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "%s %s (GET %s) %d in %s", verdict, res.Check.Name, res.Check.Path, res.Status, res.Elapsed.Round(time.Millisecond))
		if res.Attempts > 1 {
			fmt.Fprintf(w, " after %d attempts", res.Attempts)
		}
		if res.Err != nil {
			fmt.Fprintf(w, ": %v", res.Err)
		}
		fmt.Fprintln(w)
	}
}
