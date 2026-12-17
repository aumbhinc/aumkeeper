package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/totp"
)

// MaxSecondFactorTries is how many wrong codes one session may enter
// before it is ended and the person must request a new sign-in link.
const MaxSecondFactorTries = 5

// RecoveryCodeCount is how many recovery codes a person gets at a time.
const RecoveryCodeCount = 10

var (
	// ErrSecondFactorNeeded means the session waits for an authenticator
	// code. It also matches ErrNotSignedIn, so any caller that doesn't
	// know about two-factor treats the session as signed out.
	ErrSecondFactorNeeded error = secondFactorNeeded{}
	// ErrWrongCode means the code didn't match. The session may try again.
	ErrWrongCode = errors.New("that code didn't match")
	// ErrTooManyTries means the session was ended after too many wrong codes.
	ErrTooManyTries = errors.New("too many wrong codes")
	// ErrNoSetup means there is no setup waiting for a first code.
	ErrNoSetup = errors.New("no two-factor setup to finish")
	// ErrTwoFactorOff means the person doesn't have two-factor sign-in on.
	ErrTwoFactorOff = errors.New("two-factor sign-in is off")
)

type secondFactorNeeded struct{}

func (secondFactorNeeded) Error() string        { return "second factor needed" }
func (secondFactorNeeded) Is(target error) bool { return target == ErrNotSignedIn }

// TwoFactorStatus is what the settings page shows.
type TwoFactorStatus struct {
	Enabled   bool
	CodesLeft int
	// Setup is set while a new authenticator waits for its first code.
	Setup *TwoFactorSetup
}

// TwoFactorSetup is what a person copies into their authenticator app.
type TwoFactorSetup struct {
	Key string // the secret, grouped for typing
	URI string // otpauth:// link
}

// TwoFactorService runs two-factor sign-in (#468).
type TwoFactorService struct {
	repo   repository.TwoFactorRepository
	now    func() time.Time
	random func([]byte) (int, error)
}

func NewTwoFactorService(repo repository.TwoFactorRepository) *TwoFactorService {
	return &TwoFactorService{repo: repo, now: time.Now, random: rand.Read}
}

// Pending returns the person a session waits on, and how many tries are
// left. ErrNotSignedIn if the session isn't waiting for a code.
func (s *TwoFactorService) Pending(ctx context.Context, session string) (domain.User, int, error) {
	hash, ok := hashToken(session)
	if !ok {
		return domain.User{}, 0, ErrNotSignedIn
	}
	u, failures, err := s.repo.PendingSession(ctx, hash, s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return domain.User{}, 0, ErrNotSignedIn
	}
	if err != nil {
		return domain.User{}, 0, err
	}
	return u, MaxSecondFactorTries - failures, nil
}

// CompleteSignIn checks an authenticator or recovery code for a session
// that waits for one, and opens the session on success. A wrong code
// returns ErrWrongCode with the tries left; the last wrong try ends the
// session (ErrTooManyTries).
func (s *TwoFactorService) CompleteSignIn(ctx context.Context, session, code string, signOut func() error) (int, error) {
	u, left, err := s.Pending(ctx, session)
	if err != nil {
		return 0, err
	}
	hash, _ := hashToken(session)
	if left <= 0 {
		return 0, s.endSession(signOut)
	}
	ok, err := s.checkCode(ctx, u.ID, code)
	if err != nil {
		return left, err
	}
	if !ok {
		return s.wrong(ctx, hash, signOut)
	}
	return left, s.repo.CompleteSession(ctx, hash)
}

func (s *TwoFactorService) wrong(ctx context.Context, sessionHash []byte, signOut func() error) (int, error) {
	n, err := s.repo.RecordFailure(ctx, sessionHash)
	if err != nil {
		return 0, err
	}
	left := MaxSecondFactorTries - n
	if left <= 0 {
		return 0, s.endSession(signOut)
	}
	return left, ErrWrongCode
}

func (s *TwoFactorService) endSession(signOut func() error) error {
	if err := signOut(); err != nil {
		return fmt.Errorf("end session after wrong codes: %w", err)
	}
	return ErrTooManyTries
}

// checkCode accepts a current authenticator code (once) or an unused
// recovery code, for someone with two-factor on.
func (s *TwoFactorService) checkCode(ctx context.Context, userID int, code string) (bool, error) {
	st, err := s.repo.State(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	if err != nil || !st.Enabled {
		return false, err
	}
	if step, ok := totp.Match(st.Secret, code, s.now(), st.LastStep); ok {
		return s.repo.UseStep(ctx, userID, step, false, nil, nil)
	}
	if h, ok := recoveryHash(code); ok {
		return s.repo.UseRecoveryCode(ctx, userID, h)
	}
	return false, nil
}

// Status is the person's two-factor state for the settings page.
func (s *TwoFactorService) Status(ctx context.Context, userID int, email string) (TwoFactorStatus, error) {
	st, err := s.repo.State(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return TwoFactorStatus{}, nil
	}
	if err != nil {
		return TwoFactorStatus{}, err
	}
	if st.Enabled {
		return TwoFactorStatus{Enabled: true, CodesLeft: st.CodesLeft}, nil
	}
	return TwoFactorStatus{Setup: setupFor(email, st.Secret)}, nil
}

func setupFor(email string, secret []byte) *TwoFactorSetup {
	return &TwoFactorSetup{Key: totp.Grouped(secret), URI: totp.URI("AumKeeper", email, secret)}
}

// BeginSetup makes a new secret for the person's authenticator app.
func (s *TwoFactorService) BeginSetup(ctx context.Context, userID int, email string) (*TwoFactorSetup, error) {
	secret := make([]byte, totp.SecretSize)
	if _, err := s.random(secret); err != nil {
		return nil, fmt.Errorf("random secret: %w", err)
	}
	if err := s.repo.BeginSetup(ctx, userID, secret); err != nil {
		if errors.Is(err, repository.ErrTwoFactorOn) {
			return nil, ErrTwoFactorOn
		}
		return nil, err
	}
	return setupFor(email, secret), nil
}

// ErrTwoFactorOn means setup was started when two-factor is already on.
var ErrTwoFactorOn = errors.New("two-factor sign-in is already on")

// FinishSetup turns two-factor on with the first code from the app, and
// returns the recovery codes to show once. Other sessions are ended.
// Wrong codes count against the session like sign-in codes.
func (s *TwoFactorService) FinishSetup(ctx context.Context, userID int, session, code string, signOut func() error) ([]string, int, error) {
	hash, ok := hashToken(session)
	if !ok {
		return nil, 0, ErrNotSignedIn
	}
	st, err := s.repo.State(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && st.Enabled) {
		return nil, 0, ErrNoSetup
	}
	if err != nil {
		return nil, 0, err
	}
	step, ok := totp.Match(st.Secret, code, s.now(), st.LastStep)
	if !ok {
		left, err := s.wrong(ctx, hash, signOut)
		return nil, left, err
	}
	codes, hashes, err := s.newRecoveryCodes()
	if err != nil {
		return nil, 0, err
	}
	accepted, err := s.repo.UseStep(ctx, userID, step, true, hashes, hash)
	if err != nil {
		return nil, 0, err
	}
	if !accepted {
		return nil, 0, ErrNoSetup
	}
	return codes, 0, nil
}

// confirm checks a code for a settings change by someone signed in, with
// wrong codes counted against their session.
func (s *TwoFactorService) confirm(ctx context.Context, userID int, session, code string, signOut func() error) (int, error) {
	hash, ok := hashToken(session)
	if !ok {
		return 0, ErrNotSignedIn
	}
	st, err := s.repo.State(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && !st.Enabled) {
		return 0, ErrTwoFactorOff
	}
	if err != nil {
		return 0, err
	}
	ok, err = s.checkCode(ctx, userID, code)
	if err != nil {
		return 0, err
	}
	if !ok {
		return s.wrong(ctx, hash, signOut)
	}
	return 0, nil
}

// Disable turns two-factor off after a current code. An owner can't turn
// it off while their business requires it.
func (s *TwoFactorService) Disable(ctx context.Context, acct domain.Account, session, code string, signOut func() error) (int, error) {
	if acct.Workspace != nil && acct.Workspace.RequireTwoFactor && (acct.Role == domain.RoleOwner || acct.Role == domain.RoleAdmin) {
		return 0, ErrRequiredByBusiness
	}
	if left, err := s.confirm(ctx, acct.User.ID, session, code, signOut); err != nil {
		return left, err
	}
	return 0, s.repo.Disable(ctx, acct.User.ID)
}

// ErrRequiredByBusiness means the business requires two-factor of this
// person, so it can't be turned off.
var ErrRequiredByBusiness = errors.New("your business requires two-factor sign-in")

// NewRecoveryCodes replaces the person's recovery codes after a current
// code, and returns the new ones to show once.
func (s *TwoFactorService) NewRecoveryCodes(ctx context.Context, userID int, session, code string, signOut func() error) ([]string, int, error) {
	if left, err := s.confirm(ctx, userID, session, code, signOut); err != nil {
		return nil, left, err
	}
	codes, hashes, err := s.newRecoveryCodes()
	if err != nil {
		return nil, 0, err
	}
	return codes, 0, s.repo.ReplaceRecoveryCodes(ctx, userID, hashes)
}

// SetRequired turns the business's requirement on or off. Only the owner
// may, and only with two-factor on themselves, so turning it on can't
// lock them out of their own business.
func (s *TwoFactorService) SetRequired(ctx context.Context, acct domain.Account, on bool) error {
	if acct.Workspace == nil || acct.Role != domain.RoleOwner || acct.IsStore() {
		return ErrOwnerOnly
	}
	if on && !acct.TwoFactorOn {
		return ErrTwoFactorOff
	}
	return s.repo.SetRequired(ctx, acct.Workspace.ID, on)
}

// Recovery codes: ten characters from an alphabet without look-alikes
// (about 49 bits each), shown as two groups of five.
const recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

func (s *TwoFactorService) newRecoveryCodes() ([]string, [][]byte, error) {
	codes := make([]string, RecoveryCodeCount)
	hashes := make([][]byte, RecoveryCodeCount)
	buf := make([]byte, 10)
	for i := range codes {
		var b strings.Builder
		for b.Len() < 10 {
			if _, err := s.random(buf[:1]); err != nil {
				return nil, nil, fmt.Errorf("random recovery code: %w", err)
			}
			// Reject bytes past the last whole multiple, so every
			// character is equally likely.
			if int(buf[0]) >= 256-256%len(recoveryAlphabet) {
				continue
			}
			b.WriteByte(recoveryAlphabet[int(buf[0])%len(recoveryAlphabet)])
		}
		raw := b.String()
		codes[i] = raw[:5] + "-" + raw[5:]
		hashes[i], _ = recoveryHash(raw)
	}
	return codes, hashes, nil
}

// recoveryHash normalizes a typed recovery code and hashes it; ok is false
// for anything that can't be one.
func recoveryHash(code string) ([]byte, bool) {
	c := strings.ToLower(totp.Normalize(code))
	if len(c) != 10 {
		return nil, false
	}
	for _, r := range c {
		if !strings.ContainsRune(recoveryAlphabet, r) {
			return nil, false
		}
	}
	sum := sha256.Sum256([]byte(c))
	return sum[:], true
}
