package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// FeedbackMessageMax limits one piece of feedback.
const FeedbackMessageMax = 4000

var (
	// ErrFeedbackInvalid is returned for empty, too long or unknown-kind
	// feedback. Its message is safe to show.
	//lint:ignore ST1005 shown to the user as written
	ErrFeedbackInvalid = errors.New("Write a short message and choose problem, idea or praise.")
	// ErrFeedbackNotFound is returned for an unknown feedback item.
	ErrFeedbackNotFound = errors.New("feedback not found")
)

// FeedbackKinds and FeedbackStatuses list the allowed values, in order.
var (
	FeedbackKinds    = []string{domain.FeedbackProblem, domain.FeedbackIdea, domain.FeedbackPraise}
	FeedbackStatuses = []string{domain.FeedbackNew, domain.FeedbackPlanned, domain.FeedbackDone, domain.FeedbackDeclined}
)

// FeedbackService collects feedback from inside the app and lets
// AumKeeper's own team (AdminEmails) work through it.
type FeedbackService struct {
	repo   repository.FeedbackRepository
	mail   mailer.Mailer // nil: no email
	to     string        // team inbox ("" for none)
	admins []string
	base   string
}

// NewFeedbackService sends a copy of each item to inbox (if set) through
// m, and lets adminEmails review everything at /admin/feedback.
func NewFeedbackService(repo repository.FeedbackRepository, m mailer.Mailer, inbox string, adminEmails []string, baseURL string) *FeedbackService {
	var admins []string
	for _, e := range adminEmails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			admins = append(admins, e)
		}
	}
	return &FeedbackService{repo: repo, mail: m, to: strings.TrimSpace(inbox), admins: admins, base: strings.TrimRight(baseURL, "/")}
}

// IsAdmin reports whether email may see all feedback.
func (s *FeedbackService) IsAdmin(email string) bool {
	if s == nil {
		return false
	}
	return email != "" && slices.Contains(s.admins, strings.ToLower(strings.TrimSpace(email)))
}

// cleanPage keeps only an app path ("/orders?id=3"), never a full URL.
func cleanPage(page string) string {
	u, err := url.Parse(strings.TrimSpace(page))
	if err != nil || u.Host != "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return ""
	}
	p := u.Path
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	if len(p) > 300 {
		p = p[:300]
	}
	return p
}

// Submit saves feedback from a signed-in user and emails the team.
func (s *FeedbackService) Submit(ctx context.Context, acct domain.Account, kind, message, page, userAgent string) (domain.Feedback, error) {
	message = strings.TrimSpace(strings.ReplaceAll(message, "\r\n", "\n"))
	if !slices.Contains(FeedbackKinds, kind) || message == "" || utf8.RuneCountInString(message) > FeedbackMessageMax {
		return domain.Feedback{}, ErrFeedbackInvalid
	}
	if len(userAgent) > 300 {
		userAgent = userAgent[:300]
	}
	f := domain.Feedback{
		UserID: acct.User.ID, UserEmail: acct.User.Email, Kind: kind, Message: message,
		Page: cleanPage(page), UserAgent: userAgent,
	}
	if acct.Workspace != nil {
		f.WorkspaceID, f.WorkspaceName = acct.Workspace.ID, acct.Workspace.Name
	}
	saved, err := s.repo.Create(ctx, f)
	if err != nil {
		return domain.Feedback{}, err
	}
	log.Printf("💬 feedback %d (%s) from %s on %s", saved.ID, saved.Kind, saved.UserEmail, saved.Page)
	s.notify(ctx, saved)
	return saved, nil
}

func (s *FeedbackService) notify(ctx context.Context, f domain.Feedback) {
	if s.mail == nil || s.to == "" {
		return
	}
	kind := map[string]string{domain.FeedbackProblem: "Problem", domain.FeedbackIdea: "Idea", domain.FeedbackPraise: "Praise"}[f.Kind]
	body := fmt.Sprintf("%s from %s (%s)\nPage: %s\n\n%s\n\nReview and triage: %s/admin/feedback\n",
		kind, f.UserEmail, f.WorkspaceName, f.Page, f.Message, s.base)
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	subject := fmt.Sprintf("Feedback: %s from %s", strings.ToLower(kind), f.WorkspaceName)
	if err := s.mail.Send(mctx, mailer.Message{To: s.to, Subject: subject, Body: body, ReplyTo: f.UserEmail}); err != nil {
		log.Printf("❌ feedback %d email failed: %v", f.ID, err)
	}
}

// List returns feedback for the team, newest first, with counts per
// status. status "" means everything.
func (s *FeedbackService) List(ctx context.Context, status string) ([]domain.Feedback, map[string]int, error) {
	if status != "" && !slices.Contains(FeedbackStatuses, status) {
		status = ""
	}
	items, err := s.repo.List(ctx, status, 300)
	if err != nil {
		return nil, nil, err
	}
	counts, err := s.repo.Counts(ctx)
	return items, counts, err
}

// Update records what the team did with a piece of feedback. issueURL,
// when given, must be an https link (for example the GitHub issue).
func (s *FeedbackService) Update(ctx context.Context, id int, status, issueURL, note string) error {
	if !slices.Contains(FeedbackStatuses, status) {
		return ErrFeedbackInvalid
	}
	issueURL = strings.TrimSpace(issueURL)
	if issueURL != "" {
		u, err := url.Parse(issueURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || len(issueURL) > 500 {
			//lint:ignore ST1005 shown to the user as written
			return errors.New("The issue link must start with https://")
		}
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 2000 {
		note = string([]rune(note)[:2000])
	}
	err := s.repo.Update(ctx, id, status, issueURL, note)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrFeedbackNotFound
	}
	return err
}
