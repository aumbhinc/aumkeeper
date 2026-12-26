package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OwnerClaimTTL is how long an owner claim email works.
const OwnerClaimTTL = 7 * 24 * time.Hour

var (
	ErrClaimInvalid     = errors.New("this link is invalid, expired or already used")
	ErrClaimNotProspect = errors.New("not an unclaimed business")
)

// OwnerClaimService hands an unclaimed business to its owner (#869). The
// token only ever travels by email to the claim address.
type OwnerClaimService struct {
	pool     *pgxpool.Pool
	sessions *OnboardingService
	mail     mailer.Mailer
	now      func() time.Time
}

func NewOwnerClaimService(pool *pgxpool.Pool, sessions *OnboardingService, m mailer.Mailer) *OwnerClaimService {
	return &OwnerClaimService{pool: pool, sessions: sessions, mail: m, now: time.Now}
}

// Invite stores a claim and emails the link to email. The caller (admin)
// never receives the token. If the email cannot be sent the claim is revoked.
func (s *OwnerClaimService) Invite(ctx context.Context, admin string, ws int, rawEmail, claimBase string) error {
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	token, hash, err := s.sessions.newToken()
	if err != nil {
		return err
	}
	now := s.now()
	id, err := repository.CreateOwnerClaim(ctx, s.pool, admin, ws, email, hash, now, now.Add(OwnerClaimTTL))
	switch {
	case errors.Is(err, repository.ErrNotProspect):
		return ErrClaimNotProspect
	case errors.Is(err, repository.ErrAlreadyMember):
		return ErrAlreadyMember
	case err != nil:
		return err
	}
	mctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	subject, body := OwnerClaimEmail(claimBase + "/" + token)
	err = s.mail.Send(mctx, mailer.Message{To: email, Subject: subject, Body: body})
	if err != nil {
		log.Printf("❌ owner claim email (claim id=%d) failed: %v", id, err)
		_ = repository.RevokeOwnerClaim(ctx, s.pool, admin, ws, id, s.now())
		return ErrMailUnavailable
	}
	return nil
}

// OwnerClaimEmail is the one wording of the owner claim email. Invite sends
// it; the onboarding package (#1107) shows it as a draft with a placeholder
// link, so staff review exactly what the owner would receive.
func OwnerClaimEmail(link string) (subject, body string) {
	return "Your business is ready to claim on AumKeeper",
		"Hi,\n\nAumKeeper prepared a private workspace for your business, ready for you to take over as its owner.\n\n" +
			"Open this link to review it and confirm:\n\n" + link + "\n\n" +
			fmt.Sprintf("The link works once and expires in %d days.\n", int(OwnerClaimTTL.Hours()/24)) +
			"If you were not expecting it, you can ignore this email.\n\n— AumKeeper\n"
}

// Details returns the business name for an open claim token.
func (s *OwnerClaimService) Details(ctx context.Context, token string) (string, error) {
	hash, ok := hashToken(token)
	if !ok {
		return "", ErrClaimInvalid
	}
	name, err := repository.OwnerClaimDetails(ctx, s.pool, hash, s.now())
	if errors.Is(err, repository.ErrClaimInvalid) {
		return "", ErrClaimInvalid
	}
	return name, err
}

// Accept transfers ownership atomically and signs the new owner in.
func (s *OwnerClaimService) Accept(ctx context.Context, token string) (string, domain.Account, error) {
	hash, ok := hashToken(token)
	if !ok {
		return "", domain.Account{}, ErrClaimInvalid
	}
	now := s.now()
	userID, err := repository.AcceptOwnerClaim(ctx, s.pool, hash, now)
	switch {
	case errors.Is(err, repository.ErrClaimInvalid):
		return "", domain.Account{}, ErrClaimInvalid
	case errors.Is(err, repository.ErrAlreadyMember):
		return "", domain.Account{}, ErrAlreadyMember
	case err != nil:
		return "", domain.Account{}, err
	}
	return s.sessions.startSession(ctx, userID, now)
}
