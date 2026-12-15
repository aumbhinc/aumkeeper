package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// fakeAccounts is an in-memory AccountRepository.
type fakeAccounts struct {
	users      map[string]domain.User
	tokens     map[string]fakeToken
	sessions   map[string]int
	workspaces map[int]domain.Workspace
}

type fakeToken struct {
	userID  int
	expires time.Time
	used    bool
}

func newFakeAccounts() *fakeAccounts {
	return &fakeAccounts{
		users: map[string]domain.User{}, tokens: map[string]fakeToken{},
		sessions: map[string]int{}, workspaces: map[int]domain.Workspace{},
	}
}

func (f *fakeAccounts) UpsertUser(_ context.Context, email string) (domain.User, error) {
	if u, ok := f.users[email]; ok {
		return u, nil
	}
	u := domain.User{ID: len(f.users) + 1, Email: email}
	f.users[email] = u
	return u, nil
}

func (f *fakeAccounts) IssueLoginToken(ctx context.Context, id int, h []byte, now, exp time.Time, limits repository.LoginLinkLimits) (repository.LoginLinkResult, error) {
	// As the real repository: the gap runs from the newest link that still
	// works and grows with the links sent in the last 24 hours.
	var last time.Time
	hour, day := 0, 0
	for _, t := range f.tokens {
		created := t.expires.Add(-LoginLinkTTL)
		if t.userID != id || created.Before(now.Add(-24*time.Hour)) {
			continue
		}
		day++
		if !created.Before(now.Add(-time.Hour)) {
			hour++
		}
		if !t.used && now.Before(t.expires) && created.After(last) {
			last = created
		}
	}
	if !last.IsZero() && now.Sub(last) < limits.Gap(day) {
		return repository.LoginLinkTooSoon, nil
	}
	if (limits.PerHour > 0 && hour >= limits.PerHour) || (limits.PerDay > 0 && day >= limits.PerDay) {
		return repository.LoginLinkTooMany, nil
	}
	return repository.LoginLinkIssued, f.CreateLoginToken(ctx, id, h, exp)
}

func (f *fakeAccounts) ExtendSession(_ context.Context, h []byte, now, renewBefore, until time.Time) (bool, error) {
	_, ok := f.sessions[string(h)]
	return ok, nil
}

func (f *fakeAccounts) CreateLoginToken(_ context.Context, id int, h []byte, exp time.Time) error {
	f.tokens[string(h)] = fakeToken{userID: id, expires: exp}
	return nil
}

func (f *fakeAccounts) DeleteLoginToken(_ context.Context, h []byte) error {
	delete(f.tokens, string(h))
	return nil
}

func (f *fakeAccounts) ConsumeLoginToken(_ context.Context, h []byte, now time.Time) (domain.User, error) {
	t, ok := f.tokens[string(h)]
	if !ok || t.used || !now.Before(t.expires) {
		return domain.User{}, repository.ErrNotFound
	}
	t.used = true
	f.tokens[string(h)] = t
	return f.userByID(t.userID), nil
}

func (f *fakeAccounts) ConsumeLoginTokenAndCreateSession(_ context.Context, linkHash, sessionHash []byte, now, _ time.Time) (domain.User, error) {
	t, ok := f.tokens[string(linkHash)]
	if !ok || t.used || !now.Before(t.expires) {
		return domain.User{}, repository.ErrNotFound
	}
	if _, collision := f.sessions[string(sessionHash)]; collision {
		return domain.User{}, errors.New("session token collision")
	}
	t.used = true
	f.tokens[string(linkHash)] = t
	f.sessions[string(sessionHash)] = t.userID
	// As the real repository, signing in ends the user's other links.
	for k, o := range f.tokens {
		if o.userID == t.userID && !o.used {
			o.used = true
			f.tokens[k] = o
		}
	}
	return f.userByID(t.userID), nil
}

func (f *fakeAccounts) CreateSession(_ context.Context, id int, h []byte, _ time.Time) error {
	f.sessions[string(h)] = id
	return nil
}

func (f *fakeAccounts) AccountBySession(_ context.Context, h []byte, _ time.Time) (domain.Account, error) {
	id, ok := f.sessions[string(h)]
	if !ok {
		return domain.Account{}, repository.ErrNotFound
	}
	a := domain.Account{User: f.userByID(id)}
	if ws, ok := f.workspaces[id]; ok {
		a.Workspace = &ws
	}
	return a, nil
}

func (f *fakeAccounts) DeleteSession(_ context.Context, h []byte) error {
	delete(f.sessions, string(h))
	return nil
}

func (f *fakeAccounts) CreateWorkspace(_ context.Context, id int, _ string, ws domain.Workspace) (domain.Workspace, error) {
	if _, ok := f.workspaces[id]; ok {
		return domain.Workspace{}, repository.ErrWorkspaceExists
	}
	ws.ID = len(f.workspaces) + 1
	f.workspaces[id] = ws
	return ws, nil
}

func (f *fakeAccounts) userByID(id int) domain.User {
	for _, u := range f.users {
		if u.ID == id {
			return u
		}
	}
	return domain.User{}
}

type captureMail struct {
	sent []mailer.Message
	err  error
}

func (c *captureMail) Send(_ context.Context, m mailer.Message) error {
	if c.err != nil {
		return c.err
	}
	c.sent = append(c.sent, m)
	return nil
}

func linkToken(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, "?token=")
	if i < 0 {
		t.Fatalf("no link in email:\n%s", body)
	}
	return strings.Fields(body[i+len("?token="):])[0]
}

func TestNormalizeEmail(t *testing.T) {
	good := map[string]string{
		"  Owner@Example.COM ": "owner@example.com",
		"a.b+c@shop.co":        "a.b+c@shop.co",
	}
	for in, want := range good {
		if got, err := NormalizeEmail(in); err != nil || got != want {
			t.Errorf("NormalizeEmail(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "nope", "a@b", "Jane <jane@example.com>", "a@example.com\r\nBcc: x@y.z", strings.Repeat("a", 250) + "@x.com"} {
		if _, err := NormalizeEmail(in); !errors.Is(err, ErrInvalidEmail) {
			t.Errorf("NormalizeEmail(%q): want ErrInvalidEmail, got %v", in, err)
		}
	}
}

func TestSignInFlow(t *testing.T) {
	ctx := context.Background()
	repo, mail := newFakeAccounts(), &captureMail{}
	svc := NewOnboardingService(repo, mail)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	if err := svc.StartSignIn(ctx, "Owner@Example.com", "https://app.test/auth/verify"); err != nil {
		t.Fatal(err)
	}
	if len(mail.sent) != 1 || mail.sent[0].To != "owner@example.com" {
		t.Fatalf("sent: %+v", mail.sent)
	}
	if !strings.Contains(mail.sent[0].Body, "https://app.test/auth/verify?token=") {
		t.Fatalf("email has no link:\n%s", mail.sent[0].Body)
	}
	token := linkToken(t, mail.sent[0].Body)

	// A second request within the cooldown sends nothing but still succeeds.
	if err := svc.StartSignIn(ctx, "owner@example.com", "https://app.test/auth/verify"); err != nil || len(mail.sent) != 1 {
		t.Fatalf("cooldown: err=%v sent=%d", err, len(mail.sent))
	}

	if _, _, err := svc.CompleteSignIn(ctx, "garbage"); !errors.Is(err, ErrLinkInvalid) {
		t.Fatalf("garbage token: %v", err)
	}
	session, acct, err := svc.CompleteSignIn(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if acct.User.Email != "owner@example.com" || acct.Workspace != nil || session == "" {
		t.Fatalf("account: %+v session=%q", acct, session)
	}
	if _, _, err := svc.CompleteSignIn(ctx, token); !errors.Is(err, ErrLinkInvalid) {
		t.Fatalf("reused token: want ErrLinkInvalid, got %v", err)
	}

	if _, err := svc.Account(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := svc.SignOut(ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Account(ctx, session); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("after sign out: %v", err)
	}

	// Expired link.
	now = now.Add(2 * LoginLinkCooldown)
	if err := svc.StartSignIn(ctx, "owner@example.com", "https://app.test/auth/verify"); err != nil {
		t.Fatal(err)
	}
	expired := linkToken(t, mail.sent[len(mail.sent)-1].Body)
	now = now.Add(LoginLinkTTL)
	if _, _, err := svc.CompleteSignIn(ctx, expired); !errors.Is(err, ErrLinkInvalid) {
		t.Fatalf("expired token: %v", err)
	}
}

func TestStartSignInMailFailure(t *testing.T) {
	svc := NewOnboardingService(newFakeAccounts(), &captureMail{err: mailer.ErrNotConfigured})
	err := svc.StartSignIn(context.Background(), "a@example.com", "https://app.test/auth/verify")
	if !errors.Is(err, ErrMailUnavailable) {
		t.Fatalf("want ErrMailUnavailable, got %v", err)
	}
}

// A link that failed to send must not count toward the resend cooldown:
// trying again right away sends a new email.
func TestStartSignInRetryAfterMailFailure(t *testing.T) {
	accounts := newFakeAccounts()
	mail := &captureMail{err: mailer.ErrNotConfigured}
	svc := NewOnboardingService(accounts, mail)
	ctx := context.Background()
	if err := svc.StartSignIn(ctx, "a@example.com", "https://app.test/auth/verify"); !errors.Is(err, ErrMailUnavailable) {
		t.Fatal(err)
	}
	if len(accounts.tokens) != 0 {
		t.Fatal("undelivered link was kept")
	}
	mail.err = nil
	if err := svc.StartSignIn(ctx, "a@example.com", "https://app.test/auth/verify"); err != nil {
		t.Fatal(err)
	}
	if len(mail.sent) == 0 {
		t.Fatal("retry right after a failed send did not send an email")
	}
}

func TestCreateWorkspace(t *testing.T) {
	ctx := context.Background()
	svc := NewOnboardingService(newFakeAccounts(), &captureMail{})

	_, err := svc.CreateWorkspace(ctx, 1, WorkspaceInput{BusinessName: "  ", Industry: "Mining", TeamSize: "lots", State: "Ontario", SalesTaxRate: "31"})
	var verrs ValidationErrors
	if !errors.As(err, &verrs) {
		t.Fatalf("want ValidationErrors, got %v", err)
	}
	for _, f := range []string{"fullName", "businessName", "industry", "teamSize", "state", "salesTaxRate"} {
		if verrs[f] == "" {
			t.Errorf("missing error for %s", f)
		}
	}

	in := WorkspaceInput{
		FullName: " Jane   Doe ", BusinessName: "Doe's  Deli", Industry: "Retail",
		TeamSize: "2–10", State: "Texas",
	}
	ws, err := svc.CreateWorkspace(ctx, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Name != "Doe's Deli" || ws.ID == 0 {
		t.Fatalf("workspace: %+v", ws)
	}
	if _, err := svc.CreateWorkspace(ctx, 1, in); !errors.Is(err, ErrAlreadyOnboarded) {
		t.Fatalf("second workspace: %v", err)
	}
	// Business type, team size and state can be skipped.
	quick, err := svc.CreateWorkspace(ctx, 2, WorkspaceInput{FullName: "Sam", BusinessName: "Sam's Shop"})
	if err != nil || quick.Industry != "" || quick.State != "" {
		t.Fatalf("quick setup: %+v, %v", quick, err)
	}
}

// The gap between sign-in emails to one address doubles from 2 minutes
// with each link sent in a day, and stops at 20 minutes, which leaves the
// newest link at least 10 of its 30 minutes (#142).
func TestSignInLinkGapGrows(t *testing.T) {
	limits := repository.LoginLinkLimits{Cooldown: LoginLinkCooldown, MaxCooldown: LoginLinkMaxCooldown}
	want := []time.Duration{2, 2, 4, 8, 16, 20, 20, 20, 20}
	for n, w := range want {
		if got := limits.Gap(n); got != w*time.Minute {
			t.Errorf("gap after %d links: %v, want %v", n, got, w*time.Minute)
		}
	}
	if got := limits.Gap(1000); got != LoginLinkMaxCooldown {
		t.Errorf("gap after 1000 links: %v", got)
	}
	if LoginLinkMaxCooldown > LoginLinkTTL-10*time.Minute {
		t.Errorf("longest gap %v leaves the newest link less than 10 minutes", LoginLinkMaxCooldown)
	}
	if got := (repository.LoginLinkLimits{Cooldown: time.Minute}).Gap(9); got != time.Minute {
		t.Errorf("no MaxCooldown: gap %v, want it to stay at Cooldown", got)
	}
}

// A stranger asks for someone else's address as often as they like, from
// as many IPs as they like, for a whole day. The inbox gets a bounded
// number of emails, every answer is "check your email", the inbox always
// holds a link that works for at least 10 more minutes, and the real owner
// signs in with it whenever they come (#142).
func TestSignInAttackerThenOwner(t *testing.T) {
	ctx := context.Background()
	mail := &captureMail{}
	svc := NewOnboardingService(newFakeAccounts(), mail)
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	now := start
	svc.now = func() time.Time { return now }
	const victim = "victim@example.com"
	ask := func() error { return svc.StartSignIn(ctx, victim, "https://app.test/auth/verify") }

	var sentAt []time.Time
	request := func(what string) {
		t.Helper()
		before := len(mail.sent)
		if err := ask(); err != nil {
			t.Fatalf("%s at %v: %v, want the usual answer", what, now.Sub(start), err)
		}
		if len(mail.sent) > before {
			sentAt = append(sentAt, now)
		}
		if left := sentAt[len(sentAt)-1].Add(LoginLinkTTL).Sub(now); left < 10*time.Minute {
			t.Fatalf("%s at %v: newest link has only %v left", what, now.Sub(start), left)
		}
	}
	// Every 30 seconds for 24 hours.
	for now.Before(start.Add(24 * time.Hour)) {
		request("attacker")
		now = now.Add(30 * time.Second)
	}
	for i := range sentAt {
		inHour := 0
		for _, at := range sentAt[i:] {
			if at.Sub(sentAt[i]) < time.Hour {
				inHour++
			}
		}
		if inHour > 6 {
			t.Fatalf("%d emails in the hour from %v, want at most 6", inHour, sentAt[i].Sub(start))
		}
	}
	if n := len(sentAt); n > 80 {
		t.Fatalf("%d emails in a day, want at most 80", n)
	}

	// The owner arrives in the middle of a gap: nothing new is sent, and
	// the newest email in the inbox signs them in.
	now = now.Add(time.Minute)
	before := len(mail.sent)
	request("owner")
	if len(mail.sent) != before {
		t.Fatalf("owner inside the gap got a new email; want the newest one to be used")
	}
	session, acct, err := svc.CompleteSignIn(ctx, linkToken(t, mail.sent[len(mail.sent)-1].Body))
	if err != nil || session == "" || acct.User.Email != victim {
		t.Fatalf("owner signing in with the newest email: %v", err)
	}
	// Signed in, the owner can ask for a link for another device at once:
	// a used link doesn't hold the gap.
	before = len(mail.sent)
	request("owner, second device")
	if len(mail.sent) != before+1 {
		t.Fatal("owner asking after signing in got no email")
	}
	if _, _, err := svc.CompleteSignIn(ctx, linkToken(t, mail.sent[len(mail.sent)-1].Body)); err != nil {
		t.Fatalf("owner's second device: %v", err)
	}
}

// Known and unknown addresses get the same answer.
func TestSignInSameAnswerForKnownAndUnknown(t *testing.T) {
	ctx := context.Background()
	mail := &captureMail{}
	accounts := newFakeAccounts()
	svc := NewOnboardingService(accounts, mail)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	if _, err := accounts.UpsertUser(ctx, "known@example.com"); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{"known@example.com", "unknown@example.com"} {
		if err := svc.StartSignIn(ctx, email, "https://app.test/auth/verify"); err != nil {
			t.Errorf("%s: %v", email, err)
		}
		// Asked again inside the gap: same answer again.
		if err := svc.StartSignIn(ctx, email, "https://app.test/auth/verify"); err != nil {
			t.Errorf("%s again: %v", email, err)
		}
	}
	if len(mail.sent) != 2 {
		t.Errorf("%d emails, want one per address", len(mail.sent))
	}
}

func TestParseSalesTaxRate(t *testing.T) {
	for _, c := range []struct {
		in   string
		rate float64
		set  bool
		bad  bool
	}{
		{"", 0, false, false}, {"  ", 0, false, false}, {"8.25", 8.25, true, false}, {" 8.25% ", 8.25, true, false},
		{"0", 0, true, false}, {"30", 30, true, false}, {"30.001", 0, false, true}, {"-1", 0, false, true},
		{"eight", 0, false, true}, {"NaN", 0, false, true}, {"Inf", 0, false, true}, {"%", 0, false, false},
	} {
		rate, set, err := ParseSalesTaxRate(c.in)
		if rate != c.rate || set != c.set || (err != nil) != c.bad || (c.bad && !errors.Is(err, ErrTaxRate)) {
			t.Errorf("ParseSalesTaxRate(%q) = %v, %v, %v; want %v, %v, bad %v", c.in, rate, set, err, c.rate, c.set, c.bad)
		}
	}
}
