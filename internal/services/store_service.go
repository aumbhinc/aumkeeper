package services

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Store login timing. A PIN session signs out after StoreIdle without use,
// and after StoreMaxLife however busy. StoreMaxFails wrong PINs in a row
// pause the device for StoreLockFor.
const (
	StoreIdle     = 2 * time.Minute
	StoreMaxLife  = 12 * time.Hour
	StoreMaxFails = 5
	StoreLockFor  = time.Minute
	StorePINLen   = 4
)

var (
	// ErrStoreNotConfigured means STORE_PIN_KEY is missing in production.
	ErrStoreNotConfigured = errors.New("store login is not configured")
	// ErrNoStoreDevice means the browser is not a store device (or was removed).
	ErrNoStoreDevice = errors.New("not a store device")
	// ErrWrongPIN means no active staff member has that PIN.
	ErrWrongPIN = errors.New("wrong pin")
	// ErrPINTaken means another staff member already uses that PIN.
	ErrPINTaken = errors.New("pin taken")
)

// ErrStoreLocked carries when PIN entry opens again on a paused device.
type ErrStoreLocked struct{ Until time.Time }

func (e ErrStoreLocked) Error() string { return "store device paused until " + e.Until.String() }

// PINError explains why a new PIN was refused.
type PINError string

func (e PINError) Error() string { return string(e) }

// StoreService runs store login: shared devices where staff sign in with
// their PIN to see their own My Day.
type StoreService struct {
	repo   repository.StoreRepository
	key    []byte
	now    func() time.Time
	random func([]byte) (int, error)
}

// NewStoreService needs the HMAC key for PINs (STORE_PIN_KEY, at least 32
// bytes). With no key, PINs can't be set or used.
func NewStoreService(repo repository.StoreRepository, key []byte) *StoreService {
	return &StoreService{repo: repo, key: key, now: time.Now, random: rand.Read}
}

// Configured reports whether PINs can be used.
func (s *StoreService) Configured() bool { return s != nil && len(s.key) >= 32 }

func (s *StoreService) lookup(workspaceID int, pin string) []byte {
	m := hmac.New(sha256.New, s.key)
	fmt.Fprintf(m, "%d:%s", workspaceID, pin)
	return m.Sum(nil)
}

// CheckNewPIN returns a PINError for a PIN that isn't 4 digits or is too
// easy to guess.
func CheckNewPIN(pin string) error {
	if utf8.RuneCountInString(pin) != StorePINLen || strings.Trim(pin, "0123456789") != "" {
		return PINError("Use 4 digits.")
	}
	if strings.Count(pin, pin[:1]) == StorePINLen {
		return PINError("Avoid the same digit four times.")
	}
	for _, easy := range []string{"1234", "4321", "0123", "9876", "2580", "1212"} {
		if pin == easy {
			return PINError("That PIN is too easy to guess. Try another.")
		}
	}
	return nil
}

func (s *StoreService) newToken() (token string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := s.random(b); err != nil {
		return "", nil, fmt.Errorf("random token: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	return token, sum[:], nil
}

// PINStaff lists active staff and whether each has a PIN.
func (s *StoreService) PINStaff(ctx context.Context, workspaceID int) ([]domain.StorePINStaff, error) {
	return s.repo.PINStaff(ctx, workspaceID)
}

// SetPIN sets a staff member's PIN, or clears it when pin is "".
func (s *StoreService) SetPIN(ctx context.Context, workspaceID, staffID int, pin string) error {
	if !s.Configured() {
		return ErrStoreNotConfigured
	}
	var lookup []byte
	if pin != "" {
		if err := CheckNewPIN(pin); err != nil {
			return err
		}
		lookup = s.lookup(workspaceID, pin)
	}
	switch err := s.repo.SetPIN(ctx, workspaceID, staffID, lookup); {
	case errors.Is(err, repository.ErrPINTaken):
		return ErrPINTaken
	case errors.Is(err, repository.ErrNotFound):
		return ErrStaffNotFound
	default:
		return err
	}
}

// ChangeOwnPIN lets a staff member signed in on a store device change
// their PIN after typing the current one.
func (s *StoreService) ChangeOwnPIN(ctx context.Context, acct domain.Account, current, next string) error {
	if !acct.IsStore() || acct.Workspace == nil {
		return ErrNotSignedIn
	}
	if !s.Configured() {
		return ErrStoreNotConfigured
	}
	ok, err := s.repo.CheckPIN(ctx, acct.Workspace.ID, acct.StoreStaffID, s.lookup(acct.Workspace.ID, current))
	if err != nil {
		return err
	}
	if !ok {
		return ErrWrongPIN
	}
	return s.SetPIN(ctx, acct.Workspace.ID, acct.StoreStaffID, next)
}

// RegisterDevice makes the caller's browser a store login screen and
// returns the token for its device cookie.
func (s *StoreService) RegisterDevice(ctx context.Context, acct domain.Account, name string) (string, error) {
	if acct.Workspace == nil || !acct.CanManageTeam() {
		return "", ErrForbidden
	}
	if !s.Configured() {
		return "", ErrStoreNotConfigured
	}
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = "Store device"
	}
	if utf8.RuneCountInString(name) > 60 {
		name = string([]rune(name)[:60])
	}
	token, hash, err := s.newToken()
	if err != nil {
		return "", err
	}
	if _, err := s.repo.CreateDevice(ctx, acct.Workspace.ID, acct.User.ID, name, hash); err != nil {
		return "", err
	}
	return token, nil
}

// Devices lists the business's store devices.
func (s *StoreService) Devices(ctx context.Context, workspaceID int) ([]domain.StoreDevice, error) {
	return s.repo.Devices(ctx, workspaceID)
}

// RevokeDevice removes a store device and signs out whoever is on it.
func (s *StoreService) RevokeDevice(ctx context.Context, workspaceID, id int) error {
	err := s.repo.RevokeDevice(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrNoStoreDevice
	}
	return err
}

// Device returns the store device for a device cookie and its business name.
func (s *StoreService) Device(ctx context.Context, token string) (domain.StoreDevice, string, error) {
	hash, ok := hashToken(token)
	if !ok {
		return domain.StoreDevice{}, "", ErrNoStoreDevice
	}
	d, name, err := s.repo.DeviceByToken(ctx, hash)
	if errors.Is(err, repository.ErrNotFound) {
		return d, "", ErrNoStoreDevice
	}
	return d, name, err
}

// SignIn checks a PIN on a store device and returns a session token and
// the staff member's first name. ErrWrongPIN, ErrStoreLocked.
func (s *StoreService) SignIn(ctx context.Context, device domain.StoreDevice, pin string) (string, string, error) {
	if !s.Configured() {
		return "", "", ErrStoreNotConfigured
	}
	if utf8.RuneCountInString(pin) != StorePINLen || strings.Trim(pin, "0123456789") != "" {
		return "", "", ErrWrongPIN
	}
	token, hash, err := s.newToken()
	if err != nil {
		return "", "", err
	}
	staffID, first, locked, err := s.repo.SignIn(ctx, device.ID, s.lookup(device.WorkspaceID, pin), hash,
		s.now(), StoreIdle, StoreMaxLife, StoreMaxFails, StoreLockFor)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return "", "", ErrNoStoreDevice
	case err != nil:
		return "", "", err
	case staffID != 0:
		return token, first, nil
	case locked != nil && locked.After(s.now()):
		return "", "", ErrStoreLocked{Until: *locked}
	default:
		return "", "", ErrWrongPIN
	}
}

// Account returns the store account for a PIN session cookie and keeps it
// alive. ErrNotSignedIn when it ended.
func (s *StoreService) Account(ctx context.Context, token string) (domain.Account, error) {
	hash, ok := hashToken(token)
	if !ok {
		return domain.Account{}, ErrNotSignedIn
	}
	acct, err := s.repo.AccountBySession(ctx, hash, s.now(), StoreIdle)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Account{}, ErrNotSignedIn
	}
	return acct, err
}

// SignOut ends a PIN session.
func (s *StoreService) SignOut(ctx context.Context, token string) error {
	hash, ok := hashToken(token)
	if !ok {
		return nil
	}
	return s.repo.DeleteSession(ctx, hash)
}
