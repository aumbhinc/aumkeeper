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
)

// Team errors shown to users.
var (
	ErrForbidden      = errors.New("only owners and admins can manage the team")
	ErrOwnerOnly      = errors.New("only the owner can invite or cancel admins and accountants")
	ErrInvalidRole    = errors.New("choose a role")
	ErrAlreadyMember  = errors.New("that person already belongs to a workspace")
	ErrTooManyInvites = errors.New("too many pending invitations")
	ErrInviteJustSent = errors.New("that person was just invited")
	// ErrInviteUnconfirmed: the invitation is pending, but its email may not
	// have gone out (mail.ErrUnconfirmed).
	ErrInviteUnconfirmed = errors.New("the invitation email was not confirmed")
	ErrInviteInvalid     = errors.New("this invitation is invalid, expired or already used")
	ErrInviteNotFound    = errors.New("invitation not found")
	ErrMemberNotFound    = errors.New("that person is not on this team")
	ErrMemberChange      = errors.New("you cannot change this person")
)

const (
	InviteTTL = 7 * 24 * time.Hour
	// MaxPendingInvites caps open invitations per workspace.
	MaxPendingInvites = 50
)

// InviteRoles are the roles an invitation can grant.
var InviteRoles = []string{domain.RoleMember, domain.RoleAdmin, domain.RoleAccountant}

// AccountantSees says what an accountant can and can't do, on the invitation
// and in its email. It follows accountantRoutes in api/handlers.
const AccountantSees = "An accountant can read and download the reports, ledger, cash drawer, orders, invoices, purchases and business settings, with the customer and supplier details on them. " +
	"They don't see what each person is paid: the ledger shows a pay run as one total. " +
	"They can't sell or change anything, except the tax settings if the owner allows it."

// InviteRolesFor is the roles acct may invite people as: owners can
// invite members, admins and accountants, admins only members.
func InviteRolesFor(acct domain.Account) []string {
	switch {
	case !acct.CanManageTeam():
		return nil
	case acct.Role == domain.RoleOwner:
		return InviteRoles
	default:
		return []string{domain.RoleMember}
	}
}

// TeamService manages workspace members and invitations.
type TeamService struct {
	team     repository.TeamRepository
	sessions *OnboardingService
	mail     mailer.Mailer
	now      func() time.Time
}

func NewTeamService(team repository.TeamRepository, sessions *OnboardingService, m mailer.Mailer) *TeamService {
	return &TeamService{team: team, sessions: sessions, mail: m, now: time.Now}
}

// Team returns the workspace's members and pending invitations.
func (s *TeamService) Team(ctx context.Context, acct domain.Account) ([]domain.Member, []domain.Invitation, error) {
	if acct.Workspace == nil {
		return nil, nil, ErrNoWorkspace
	}
	members, err := s.team.Members(ctx, acct.Workspace.ID)
	if err != nil {
		return nil, nil, err
	}
	invites, err := s.team.PendingInvites(ctx, acct.Workspace.ID, s.now())
	if err != nil {
		return nil, nil, err
	}
	return members, invites, nil
}

// Invite emails an invitation to join acct's workspace. inviteBase is the
// absolute URL of the invite page, e.g. "https://app.example.com/invite".
// Inviting an email again replaces its open invitation (a resend).
func (s *TeamService) Invite(ctx context.Context, acct domain.Account, rawEmail, role, inviteBase string) error {
	if !acct.CanManageTeam() {
		return ErrForbidden
	}
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	if !contains(InviteRoles, role) {
		return ErrInvalidRole
	}
	if !contains(InviteRolesFor(acct), role) {
		return ErrOwnerOnly
	}
	has, err := s.team.EmailHasWorkspace(ctx, email)
	if err != nil {
		return err
	}
	if has {
		return ErrAlreadyMember
	}
	now := s.now()
	n, err := s.team.CountPendingInvites(ctx, acct.Workspace.ID, now)
	if err != nil {
		return err
	}
	if n >= MaxPendingInvites {
		return ErrTooManyInvites
	}

	token, hash, err := s.sessions.newToken()
	if err != nil {
		return err
	}
	// From here the invitation and its email finish together, even if the
	// browser has gone: otherwise an invitation nobody received is pending.
	ctx = context.WithoutCancel(ctx)
	inv, err := s.team.CreateInvite(ctx, domain.Invitation{
		WorkspaceID: acct.Workspace.ID, Email: email, Role: role, ExpiresAt: now.Add(InviteTTL),
	}, acct.User.ID, hash)
	if errors.Is(err, repository.ErrDuplicate) {
		return ErrInviteJustSent
	}
	if err != nil {
		return err
	}

	inviter := acct.User.FullName
	if inviter == "" {
		inviter = acct.User.Email
	}
	about := ""
	if role == domain.RoleAccountant {
		about = AccountantSees + "\n\n"
	}
	mctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	err = s.mail.Send(mctx, mailer.Message{
		To:      email,
		Subject: fmt.Sprintf("%s invited you to %s on AumKeeper", inviter, acct.Workspace.Name),
		Body: "Hi,\n\n" +
			fmt.Sprintf("%s invited you to join %s on AumKeeper as %s.\n\n", inviter, acct.Workspace.Name, roleLabel(role)) +
			about +
			"Accept the invitation here:\n\n" +
			inviteBase + "?token=" + token + "\n\n" +
			fmt.Sprintf("The link works once and expires in %d days.\n", int(InviteTTL.Hours()/24)) +
			"If you were not expecting it, you can ignore this email.\n\n" +
			"— AumKeeper\n",
	})
	if err != nil {
		log.Printf("❌ invite email (invite id=%d) failed: %v", inv.ID, err)
		if errors.Is(err, mailer.ErrUnconfirmed) {
			return ErrInviteUnconfirmed // the link may have arrived: keep it working
		}
		// Nobody has its link, so it isn't pending, and can be sent again now.
		if rerr := s.team.RevokeInvite(ctx, acct.Workspace.ID, inv.ID, ""); rerr != nil {
			log.Printf("❌ remove unsent invite id=%d: %v", inv.ID, rerr)
		}
		return ErrMailUnavailable
	}
	return nil
}

// Revoke cancels a pending invitation in acct's workspace.
func (s *TeamService) Revoke(ctx context.Context, acct domain.Account, inviteID int) error {
	if !acct.CanManageTeam() {
		return ErrForbidden
	}
	onlyRole := ""
	if acct.Role != domain.RoleOwner {
		onlyRole = domain.RoleMember
	}
	err := s.team.RevokeInvite(ctx, acct.Workspace.ID, inviteID, onlyRole)
	if errors.Is(err, repository.ErrNotFound) {
		if onlyRole != "" {
			// It may exist as an admin invitation the caller cannot cancel.
			return ErrOwnerOnly
		}
		return ErrInviteNotFound
	}
	return err
}

// RemoveMember takes someone off acct's team. Owners can remove admins,
// members and accountants, admins only members.
func (s *TeamService) RemoveMember(ctx context.Context, acct domain.Account, userID int) error {
	if !acct.CanManageTeam() {
		return ErrForbidden
	}
	return memberErr(s.team.RemoveMember(ctx, acct.Workspace.ID, acct.User.ID, userID))
}

// SetMemberRole gives someone another of the InviteRoles. Only the owner may.
func (s *TeamService) SetMemberRole(ctx context.Context, acct domain.Account, userID int, role string) error {
	if !acct.CanManageTeam() {
		return ErrForbidden
	}
	if !contains(InviteRoles, role) {
		return ErrInvalidRole
	}
	return memberErr(s.team.SetMemberRole(ctx, acct.Workspace.ID, acct.User.ID, userID, role))
}

func memberErr(err error) error {
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ErrMemberNotFound
	case errors.Is(err, repository.ErrNotAllowed):
		return ErrMemberChange
	}
	return err
}

// InviteDetails returns an open invitation and its workspace's name, for
// the accept page.
func (s *TeamService) InviteDetails(ctx context.Context, token string) (domain.Invitation, string, error) {
	hash, ok := hashToken(token)
	if !ok {
		return domain.Invitation{}, "", ErrInviteInvalid
	}
	inv, ws, err := s.team.InviteByToken(ctx, hash, s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Invitation{}, "", ErrInviteInvalid
	}
	return inv, ws, err
}

// Accept uses an invitation, signs the invited person in and returns their
// new session's cookie value and account.
func (s *TeamService) Accept(ctx context.Context, token string) (string, domain.Account, error) {
	hash, ok := hashToken(token)
	if !ok {
		return "", domain.Account{}, ErrInviteInvalid
	}
	now := s.now()
	userID, err := s.team.AcceptInvite(ctx, hash, now)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return "", domain.Account{}, ErrInviteInvalid
	case errors.Is(err, repository.ErrAlreadyMember):
		return "", domain.Account{}, ErrAlreadyMember
	case err != nil:
		return "", domain.Account{}, err
	}
	return s.sessions.startSession(ctx, userID, now)
}

func roleLabel(role string) string {
	switch role {
	case domain.RoleOwner:
		return "an owner"
	case domain.RoleAdmin:
		return "an admin"
	case domain.RoleAccountant:
		return "their accountant"
	default:
		return "a member"
	}
}
