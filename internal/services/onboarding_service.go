package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"math"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// Onboarding errors shown to users.
var (
	ErrInvalidEmail    = errors.New("enter a valid email address")
	ErrLinkInvalid     = errors.New("this sign-in link is invalid, expired or already used")
	ErrMailUnavailable = errors.New("we could not send the sign-in email")
	ErrNotSignedIn     = errors.New("not signed in")
	// ErrTooManyLinks means this address has had the most sign-in emails
	// allowed for now; the newest one in the inbox still works.
	ErrTooManyLinks     = errors.New("too many sign-in links")
	ErrAlreadyOnboarded = errors.New("you already have a workspace")
)

const (
	LoginLinkTTL = 30 * time.Minute
	// SessionTTL is how long a session lasts without use. Each use in its
	// last SessionRenewWithin pushes it back out to SessionTTL, so people
	// who use AumKeeper regularly stay signed in.
	SessionTTL         = 90 * 24 * time.Hour
	SessionRenewWithin = 60 * 24 * time.Hour
	// LoginLinkCooldown is the first gap between two sign-in emails to the
	// same address. Each further link in 24 hours doubles it (2, 4, 8, 16
	// minutes) up to LoginLinkMaxCooldown, so many visitors together can
	// send one inbox about 6 emails in the first hour and 3 an hour after.
	// There is no hourly or daily cap per address: anyone can ask for a
	// link for any address, so a cap would let a stranger use it up and keep
	// the real owner out for hours (#142). Instead a request inside the gap
	// sends nothing, and the newest link in the inbox still works: the gap
	// runs from the newest unused link and never passes LoginLinkMaxCooldown,
	// which leaves that link at least 10 of its 30 minutes. Each visitor IP
	// is limited as well (OnboardingHandler.SignInLimit).
	LoginLinkCooldown    = 2 * time.Minute
	LoginLinkMaxCooldown = 20 * time.Minute
	mailTimeout          = 8 * time.Second
)

// IndustryRestaurant is the setup choice that gets menu wording (#1296).
const IndustryRestaurant = "Restaurant & food service"

// Choices offered on the workspace setup form.
var (
	Industries = []string{
		"Retail", IndustryRestaurant, "Wholesale & distribution",
		"Beauty & wellness", "Auto & repair", "Professional services",
		"Construction & trades", "Healthcare", "Manufacturing", "Other",
	}
	TeamSizes = []string{"Just me", "2–10", "11–50", "51–200", "200+"}
	// USStates are the default country's regions; currency.LocalFor has
	// every country's.
	USStates = currency.LocalFor(currency.DefaultCountry).Regions
	// USTimeZones are the zones listed on the setup form. The page adds the
	// browser's own zone when it is not one of these, and the server
	// accepts any zone the Data page would (config.ParseBusinessLocation).
	// A state can span several zones, so none is picked from the state.
	USTimeZones = []TimeZoneChoice{
		{"America/New_York", "Eastern time (New York)"},
		{"America/Chicago", "Central time (Chicago)"},
		{"America/Denver", "Mountain time (Denver)"},
		{"America/Phoenix", "Arizona, no daylight saving (Phoenix)"},
		{"America/Los_Angeles", "Pacific time (Los Angeles)"},
		{"America/Anchorage", "Alaska time (Anchorage)"},
		{"Pacific/Honolulu", "Hawaii time (Honolulu)"},
		{"America/Puerto_Rico", "Atlantic time (Puerto Rico)"},
	}
)

// TimeZoneChoice is one option of the setup form's time zone list.
type TimeZoneChoice struct {
	Value, Label string
}

// SetupTimeZones lists the setup form's zones. A valid zone that was
// posted but is not listed (the browser's own, added by the page) stays
// selectable when the form is shown again.
func SetupTimeZones(posted string) []TimeZoneChoice {
	out := append(make([]TimeZoneChoice, 0, len(USTimeZones)+2), USTimeZones...)
	for _, c := range currency.OfferedCountries() {
		if zone := currency.LocalFor(c.Code).TimeZone; zone != "" {
			out = append(out, TimeZoneChoice{Value: zone, Label: c.Name + " time"})
		}
	}
	if posted == "" {
		return out
	}
	for _, c := range out {
		if c.Value == posted {
			return out
		}
	}
	if _, err := config.ParseBusinessLocation(posted); err == nil {
		out = append(out, TimeZoneChoice{Value: posted, Label: posted})
	}
	return out
}

// WorkspaceInput is the workspace setup form.
type WorkspaceInput struct {
	FullName     string
	BusinessName string
	Industry     string
	TeamSize     string
	State        string
	SalesTaxRate string // optional, percent as typed; blank means not set yet
	TimeZone     string // optional IANA name; blank keeps the deployment default
	Country      string // ISO code; blank means the default country (#1341)
	// Quick is the one-question setup (#1204): the owner's name is
	// optional and can be added later from the Later list.
	Quick bool
}

// ParseSalesTaxRate reads a sales tax rate as an owner types it ("8.25",
// "8.25%"). Blank means not set (set is false): AumKeeper never guesses a
// rate. Anything else must be a number from 0 to domain.MaxSalesTaxRate,
// or ErrTaxRate.
func ParseSalesTaxRate(s string) (rate float64, set bool, err error) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	if s == "" {
		return 0, false, nil
	}
	v, perr := strconv.ParseFloat(s, 64)
	if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > domain.MaxSalesTaxRate {
		return 0, false, ErrTaxRate
	}
	return v, true, nil
}

// ValidationErrors maps a form field name to a message.
type ValidationErrors map[string]string

func (v ValidationErrors) Error() string { return "invalid workspace details" }

// OnboardingService runs passwordless sign-up / sign-in and workspace setup.
type OnboardingService struct {
	repo   repository.AccountRepository
	mail   mailer.Mailer
	now    func() time.Time
	random func([]byte) (int, error)
	// platformAdmin reports whether an email is AumKeeper staff
	// (ADMIN_EMAILS). Nil: nobody is.
	platformAdmin func(email string) bool
}

func NewOnboardingService(repo repository.AccountRepository, m mailer.Mailer) *OnboardingService {
	return &OnboardingService{repo: repo, mail: m, now: time.Now, random: rand.Read}
}

// WithPlatformAdmins marks every account whose sign-in email isAdmin
// accepts as AumKeeper staff (Account.PlatformAdmin). Pass the same check
// the staff pages use, so the two can never disagree.
func (s *OnboardingService) WithPlatformAdmins(isAdmin func(email string) bool) *OnboardingService {
	s.platformAdmin = isAdmin
	return s
}

// staff sets Account.PlatformAdmin from the person's sign-in email. A PIN
// sign-in on a store device has no email and is never staff.
func (s *OnboardingService) staff(acct domain.Account) domain.Account {
	acct.PlatformAdmin = s.platformAdmin != nil && acct.User.Email != "" &&
		!acct.IsStore() && s.platformAdmin(acct.User.Email)
	return acct
}

// NormalizeEmail trims and lower-cases an address and checks it is a bare
// address (no display name).
func NormalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > 254 {
		return "", ErrInvalidEmail
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email[strings.LastIndex(email, "@"):], ".") {
		return "", ErrInvalidEmail
	}
	return email, nil
}

// StartSignIn emails a one-time sign-in link to the address, creating the
// user on first use. linkBase is the absolute URL of the verify page, e.g.
// "https://app.example.com/auth/verify". The result does not reveal whether
// the address was already registered.
func (s *OnboardingService) StartSignIn(ctx context.Context, rawEmail, linkBase string) error {
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	user, err := s.repo.UpsertUser(ctx, email)
	if err != nil {
		return err
	}

	token, hash, err := s.newToken()
	if err != nil {
		return err
	}
	// The limits are checked and the link stored in one step, so requests
	// for the same address that arrive together cannot each get an email.
	now := s.now()
	issued, err := s.repo.IssueLoginToken(ctx, user.ID, hash, now, now.Add(LoginLinkTTL), repository.LoginLinkLimits{
		Cooldown: LoginLinkCooldown, MaxCooldown: LoginLinkMaxCooldown,
	})
	if err != nil {
		return err
	}
	switch issued {
	case repository.LoginLinkIssued:
	case repository.LoginLinkTooSoon:
		// A link that still works was sent recently; the user is told to
		// use the newest email, the same answer as when one is sent.
		return nil
	case repository.LoginLinkTooMany:
		return ErrTooManyLinks
	default:
		return fmt.Errorf("issue sign-in link: unexpected result %d", issued)
	}

	link := linkBase + "?token=" + token
	mctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	err = s.mail.Send(mctx, mailer.Message{
		To:      email,
		Subject: "Your AumKeeper sign-in link",
		Body: "Hi,\n\n" +
			"Tap this link to sign in to AumKeeper:\n\n" +
			link + "\n\n" +
			"Open it on the phone or computer where you want to use AumKeeper. " +
			fmt.Sprintf("It works once, within %d minutes, and keeps you signed in on that device.\n\n", int(LoginLinkTTL.Minutes())) +
			domain.SignInEmailNewLine() + "\n\n" +
			"Didn't ask for this? You can ignore this email; nobody can sign in without the link.\n\n" +
			"— AumKeeper\n",
	})
	if err != nil {
		log.Printf("❌ sign-in email to user id=%d failed: %v", user.ID, err)
		// The link never arrived: remove it so the user can try again
		// right away instead of being told to check an empty inbox.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if derr := s.repo.DeleteLoginToken(dctx, hash); derr != nil {
			log.Printf("❌ remove undelivered sign-in link: %v", derr)
		}
		return ErrMailUnavailable
	}
	return nil
}

// RenewSession keeps a regularly used session alive: when it is used in
// its last SessionRenewWithin, it is extended to SessionTTL from now. It
// writes at most about once a month per session.
func (s *OnboardingService) RenewSession(ctx context.Context, sessionToken string) error {
	hash, ok := hashToken(sessionToken)
	if !ok {
		return ErrNotSignedIn
	}
	now := s.now()
	_, err := s.repo.ExtendSession(ctx, hash, now, now.Add(SessionRenewWithin), now.Add(SessionTTL))
	return err
}

// CompleteSignIn uses a sign-in link token and returns a new session token
// (for the cookie) and the signed-in account.
func (s *OnboardingService) CompleteSignIn(ctx context.Context, token string) (string, domain.Account, error) {
	hash, ok := hashToken(token)
	if !ok {
		return "", domain.Account{}, ErrLinkInvalid
	}
	// Generate the session token before touching the one-time link, so a
	// random-source failure cannot consume a usable login link.
	session, sessionHash, err := s.newToken()
	if err != nil {
		return "", domain.Account{}, err
	}
	now := s.now()
	_, err = s.repo.ConsumeLoginTokenAndCreateSession(ctx, hash, sessionHash, now, now.Add(SessionTTL))
	if errors.Is(err, repository.ErrNotFound) {
		return "", domain.Account{}, ErrLinkInvalid
	}
	if err != nil {
		return "", domain.Account{}, err
	}
	acct, err := s.repo.AccountBySession(ctx, sessionHash, now)
	if err != nil {
		return "", domain.Account{}, err
	}
	return session, s.staff(acct), nil
}

// startSession creates a session for the user and returns its cookie
// value and the account (loaded through the session, so the workspace and
// role come with it).
func (s *OnboardingService) startSession(ctx context.Context, userID int, now time.Time) (string, domain.Account, error) {
	session, sessionHash, err := s.newToken()
	if err != nil {
		return "", domain.Account{}, err
	}
	if err := s.repo.CreateSession(ctx, userID, sessionHash, now.Add(SessionTTL)); err != nil {
		return "", domain.Account{}, err
	}
	acct, err := s.repo.AccountBySession(ctx, sessionHash, now)
	if err != nil {
		return "", domain.Account{}, err
	}
	return session, s.staff(acct), nil
}

// Account returns the account for a session cookie value.
func (s *OnboardingService) Account(ctx context.Context, session string) (domain.Account, error) {
	hash, ok := hashToken(session)
	if !ok {
		return domain.Account{}, ErrNotSignedIn
	}
	acct, err := s.repo.AccountBySession(ctx, hash, s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Account{}, ErrNotSignedIn
	}
	if err == nil && acct.SecondFactorPending {
		// Two-factor sign-in (#468): nothing opens until the code is in.
		return domain.Account{}, ErrSecondFactorNeeded
	}
	if err != nil {
		return domain.Account{}, err
	}
	return s.staff(acct), nil
}

// SignOut ends the session.
func (s *OnboardingService) SignOut(ctx context.Context, session string) error {
	hash, ok := hashToken(session)
	if !ok {
		return nil
	}
	return s.repo.DeleteSession(ctx, hash)
}

// CreateWorkspace validates the setup form and creates the user's first
// workspace. Validation problems come back as ValidationErrors.
func (s *OnboardingService) CreateWorkspace(ctx context.Context, userID int, in WorkspaceInput) (domain.Workspace, error) {
	in.FullName = strings.Join(strings.Fields(in.FullName), " ")
	in.BusinessName = strings.Join(strings.Fields(in.BusinessName), " ")

	errs := ValidationErrors{}
	switch n := utf8.RuneCountInString(in.FullName); {
	case n == 0 && !in.Quick:
		errs["fullName"] = "Enter your name."
	case n > 120:
		errs["fullName"] = "Keep your name under 120 characters."
	}
	switch n := utf8.RuneCountInString(in.BusinessName); {
	case n == 0:
		errs["businessName"] = "Enter your business name."
	case n > 120:
		errs["businessName"] = "Keep the business name under 120 characters."
	}
	// Business type, team size and state are optional (they help us, not
	// the app), but must be one of the choices when given.
	if in.Industry != "" && !contains(Industries, in.Industry) {
		errs["industry"] = "Choose a business type."
	}
	if in.TeamSize != "" && !contains(TeamSizes, in.TeamSize) {
		errs["teamSize"] = "Choose a team size."
	}
	// The currency follows from the country, so the country has to be one
	// owners are offered; a crafted form can't pick another.
	in.Country = strings.TrimSpace(in.Country)
	if in.Country == "" {
		in.Country = currency.DefaultCountry
	}
	local := currency.LocalFor(in.Country)
	if !currency.Offered(in.Country) {
		errs["country"] = "Choose a country from the list."
	}
	if in.State != "" && !local.HasRegion(in.State) {
		errs["state"] = "Choose a " + strings.ToLower(local.RegionName) + "."
	}
	if _, _, err := ParseSalesTaxRate(in.SalesTaxRate); err != nil {
		errs["salesTaxRate"] = fmt.Sprintf("Enter a rate from 0 to %d, such as 8.25, or leave it blank.", domain.MaxSalesTaxRate)
	}
	// The same rule as the Data page, so setup cannot save a zone that
	// page would refuse.
	in.TimeZone = strings.TrimSpace(in.TimeZone)
	if in.TimeZone == "" || (in.Quick && local.TimeZone != "") {
		// A country with one time zone: use it. The quick page sends the
		// device's zone, which is wrong for an owner setting up abroad.
		in.TimeZone = local.TimeZone
	}
	if in.TimeZone != "" {
		if _, err := config.ParseBusinessLocation(in.TimeZone); err != nil {
			errs["timeZone"] = "Choose your time zone from the list, or choose Not sure yet."
		}
	}
	if len(errs) > 0 {
		return domain.Workspace{}, errs
	}

	ws, err := s.repo.CreateWorkspace(ctx, userID, in.FullName, domain.Workspace{
		Name: in.BusinessName, Industry: in.Industry, TeamSize: in.TeamSize, State: in.State,
		TimeZone: in.TimeZone, Country: in.Country,
	})
	if errors.Is(err, repository.ErrWorkspaceExists) {
		return domain.Workspace{}, ErrAlreadyOnboarded
	}
	return ws, err
}

// newToken returns a random URL-safe token and its SHA-256 hash.
func (s *OnboardingService) newToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := s.random(b); err != nil {
		return "", nil, fmt.Errorf("random token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	return token, sum[:], nil
}

// hashToken hashes a token received from a client; ok is false for values
// that cannot be one of ours.
func hashToken(token string) ([]byte, bool) {
	if len(token) != 43 {
		return nil, false
	}
	if _, err := base64.RawURLEncoding.DecodeString(token); err != nil {
		return nil, false
	}
	sum := sha256.Sum256([]byte(token))
	return sum[:], true
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
