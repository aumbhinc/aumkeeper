// Command deploycheck is used by the deploy workflow (#613):
//
//	deploycheck smoke -base https://aumkeeper.com [-only signed-in] [-drill]
//	    Load /readyz, the home page, the sign-in form and a features page,
//	    and, when SMOKE_SESSION is set, the dashboard as the smoke account
//	    (an ordinary merchant, which must get 404 from /admin/prospects);
//	    when SMOKE_ADMIN_SESSION is set, /admin/prospects as the admin one.
//	    The two must be different accounts. A check whose session is not
//	    set is reported UNVERIFIED, never PASS, and the last line says
//	    which signed-in checks were not verified.
//	    Exit 0 when all checks that ran pass, 3 when only a session was
//	    rejected, 2 when the two sessions are the same, 1 otherwise.
//	    -drill fails on purpose (rollback rehearsal; staging only).
//	deploycheck live-image < releases.json
//	    Print image=… and commit=… for the newest completed release in
//	    `flyctl releases --json`, in the GITHUB_OUTPUT format.
//	deploycheck plan-rollback -image IMG -commit SHA [-added FILE]
//	    Decide whether rolling back to IMG is safe to do automatically.
//	    FILE lists the files the deploy added (git diff --diff-filter=A
//	    --name-only); leave -added out when that list is unknown. Prints
//	    automatic=true|false and reason=… in the GITHUB_OUTPUT format.
//	deploycheck alert -subject TEXT < body
//	    Email ALERT_EMAILS (or ADMIN_EMAILS) through SMTP_HOST etc., the
//	    same settings the app uses for its own alerts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"aumkeeper/internal/alerts"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/smoke"
)

const (
	exitOK              = 0
	exitFailed          = 1
	exitUsage           = 2
	exitSessionRejected = 3
)

// storeSlugPattern is a store web address, as in handlers.storeSlugPattern.
var storeSlugPattern = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: deploycheck smoke|live-image|plan-rollback|alert [flags]")
		return exitUsage
	}
	switch args[0] {
	case "smoke":
		return runSmoke(args[1:], stdout, stderr, getenv)
	case "live-image":
		return runLiveImage(stdin, stdout, stderr)
	case "plan-rollback":
		return runPlanRollback(args[1:], stdout, stderr)
	case "alert":
		return runAlert(args[1:], stdin, stderr, getenv)
	}
	fmt.Fprintf(stderr, "unknown command %q\n", args[0])
	return exitUsage
}

func runSmoke(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("smoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "", "origin to check, e.g. https://aumkeeper.com")
	only := fs.String("only", "", `"signed-in" runs only the signed-in checks, "store" only the live store check`)
	drill := fs.Bool("drill", false, "fail on purpose to rehearse a rollback")
	attempts := fs.Int("attempts", 3, "tries per check")
	delay := fs.Duration("delay", 5*time.Second, "wait between tries")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if err := checkBase(*base); err != nil {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	session := strings.TrimSpace(getenv("SMOKE_SESSION"))
	adminSession := strings.TrimSpace(getenv("SMOKE_ADMIN_SESSION"))
	if session != "" && session == adminSession {
		// The merchant check proves that account is not staff, so one
		// account cannot stand in for both.
		fmt.Fprintln(stderr, "SMOKE_SESSION and SMOKE_ADMIN_SESSION are the same session; use an ordinary merchant account and a separate staff account (docs/deploy-smoke.md)")
		return exitUsage
	}
	var unverified []string
	unverify := func(list []smoke.Check, envName string) {
		for _, c := range list {
			fmt.Fprintf(stdout, "UNVERIFIED %s (GET %s): %s is not set, so this was not checked\n", c.Name, c.Path, envName)
			unverified = append(unverified, c.Name)
		}
	}
	signedIn := func() []smoke.Check {
		if session == "" {
			unverify(smoke.SignedIn, "SMOKE_SESSION")
			return nil
		}
		return smoke.SignedIn
	}
	adminChecks := func() []smoke.Check {
		if adminSession == "" {
			unverify(smoke.AdminSignedIn, "SMOKE_ADMIN_SESSION")
			return nil
		}
		return smoke.AdminSignedIn
	}
	storeSlug := strings.TrimSpace(getenv("SMOKE_STORE_SLUG"))
	if storeSlug != "" && !storeSlugPattern.MatchString(storeSlug) {
		fmt.Fprintf(stderr, "SMOKE_STORE_SLUG %q is not a store address (docs/deploy-smoke.md)\n", storeSlug)
		return exitUsage
	}
	var checks []smoke.Check
	switch *only {
	case "":
		checks = append(checks, smoke.Public...)
		if storeSlug == "" {
			fmt.Fprintln(stdout, "UNVERIFIED live store page (GET /shop/<SMOKE_STORE_SLUG>): SMOKE_STORE_SLUG is not set, so no live store was checked")
			unverified = append(unverified, "live store page")
		} else {
			checks = append(checks, smoke.Storefront(storeSlug))
		}
		checks = append(checks, signedIn()...)
		checks = append(checks, adminChecks()...)
	case "signed-in":
		checks = append(append(checks, signedIn()...), adminChecks()...)
		if session == "" {
			return exitSessionRejected
		}
	case "store":
		// Run before a deploy, on the live release: a store its owner has
		// made private, or that is missing, must not roll back a good
		// deploy, so the workflow only uses the store check if this passes.
		if storeSlug == "" {
			fmt.Fprintln(stderr, "-only store needs SMOKE_STORE_SLUG")
			return exitUsage
		}
		checks = append(checks, smoke.Storefront(storeSlug))
	default:
		fmt.Fprintf(stderr, "-only %q: want signed-in or store\n", *only)
		return exitUsage
	}
	r := &smoke.Runner{BaseURL: *base, Session: session, AdminSession: adminSession, Attempts: *attempts, Delay: *delay}
	results, err := r.Run(context.Background(), checks)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	if *only != "store" { // the precheck itself must fail on a hidden store
		var hidden []smoke.Result
		results, hidden = smoke.SplitHidden(results)
		for _, res := range hidden {
			fmt.Fprintf(stdout, "UNVERIFIED %s (GET %s): 404. It loaded before this deploy, so its owner hid it or this release lost it. No rollback for that alone; open the store and check\n", res.Check.Name, res.Check.Path)
			unverified = append(unverified, res.Check.Name+" (404, check by hand)")
		}
	}
	smoke.Report(stdout, results)
	if len(unverified) > 0 {
		fmt.Fprintf(stdout, "NOT VERIFIED: %d check(s) proved nothing: %s\n", len(unverified), strings.Join(unverified, "; "))
	}
	if *drill {
		fmt.Fprintln(stdout, "FAIL rollback drill: failing on purpose")
		return exitFailed
	}
	if !smoke.Failed(results) {
		return exitOK
	}
	onlySession := true
	for _, res := range results {
		if res.Err != nil && !(res.Check.SignedIn && errors.Is(res.Err, smoke.ErrSessionRejected)) {
			onlySession = false
		}
	}
	if onlySession {
		return exitSessionRejected
	}
	return exitFailed
}

// checkBase allows https, or http to this machine for tests.
func checkBase(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return fmt.Errorf("-base %q: want an origin such as https://aumkeeper.com", raw)
	}
	if u.Scheme == "https" {
		return nil
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); u.Scheme == "http" && (host == "localhost" || (ip != nil && ip.IsLoopback())) {
		return nil
	}
	return fmt.Errorf("-base %q: must be https (the session cookie is sent to it)", raw)
}

func runLiveImage(stdin io.Reader, stdout, stderr io.Writer) int {
	data, err := io.ReadAll(io.LimitReader(stdin, 8<<20))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	rel, err := smoke.LiveImage(data)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	fmt.Fprintf(stdout, "image=%s\ncommit=%s\nversion=%d\n", oneLine(rel.ImageRef), smoke.CommitFromImage(rel.ImageRef), rel.Version)
	return exitOK
}

func runPlanRollback(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plan-rollback", flag.ContinueOnError)
	fs.SetOutput(stderr)
	image := fs.String("image", "", "image of the release to roll back to")
	commit := fs.String("commit", "", "commit of that release")
	addedFile := fs.String("added", "", "file listing the files this deploy added")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	var added []string
	diffOK := false
	if *addedFile != "" {
		data, err := os.ReadFile(*addedFile)
		if err == nil {
			added, diffOK = strings.Split(string(data), "\n"), true
		} else {
			fmt.Fprintln(stderr, err)
		}
	}
	plan := smoke.PlanRollback(strings.TrimSpace(*image), strings.TrimSpace(*commit), added, diffOK)
	fmt.Fprintf(stdout, "automatic=%t\nreason=%s\nmigrations=%s\n", plan.Automatic, oneLine(plan.Reason), oneLine(strings.Join(plan.Migrations, " ")))
	return exitOK
}

func runAlert(args []string, stdin io.Reader, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("alert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	subject := fs.String("subject", "", "email subject")
	if err := fs.Parse(args); err != nil || strings.TrimSpace(*subject) == "" {
		fmt.Fprintln(stderr, "alert: -subject is required")
		return exitUsage
	}
	body, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	to := alerts.Recipients(getenv("ALERT_EMAILS"), getenv("ADMIN_EMAILS"))
	mailer := mail.FromEnv()
	if _, off := mailer.(mail.Disabled); off || len(to) == 0 {
		fmt.Fprintln(stderr, "alert email not sent: set ALERT_EMAILS and SMTP_HOST (with SMTP_USERNAME, SMTP_PASSWORD, MAIL_FROM) as repository secrets")
		return exitFailed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	failed := false
	for _, addr := range to {
		if err := mailer.Send(ctx, mail.Message{To: addr, Subject: oneLine(*subject), Body: string(body)}); err != nil {
			fmt.Fprintf(stderr, "alert email to %s failed: %v\n", addr, err)
			failed = true
		}
	}
	if failed {
		return exitFailed
	}
	return exitOK
}

// oneLine keeps a value on one GITHUB_OUTPUT line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
