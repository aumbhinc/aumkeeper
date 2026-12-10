package services

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Checklist errors, shown to the person as a sentence each.
var (
	ErrChecklistName    = errors.New("give the checklist a name of up to 60 characters")
	ErrChecklistItems   = errors.New("list 1 to 40 items, one per line, each up to 200 characters")
	ErrTooManyLists     = errors.New("a business can keep up to 12 checklists")
	ErrChecklistMissing = errors.New("that checklist or item no longer exists")
)

// ChecklistService runs the daily checklists: owners and admins set them
// up; anyone in the business ticks items for the business day.
type ChecklistService struct {
	repo repository.ChecklistRepository
	loc  *time.Location
	now  func() time.Time
}

func NewChecklistService(repo repository.ChecklistRepository, loc *time.Location) *ChecklistService {
	if loc == nil {
		loc = time.UTC
	}
	return &ChecklistService{repo: repo, loc: loc, now: time.Now}
}

// Today is the business day in the workspace's time zone (midnight UTC).
func (s *ChecklistService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// ForToday returns the active checklists with today's ticks.
func (s *ChecklistService) ForToday(ctx context.Context, acct domain.Account) ([]domain.Checklist, error) {
	if acct.Workspace == nil {
		return nil, ErrNoWorkspace
	}
	return s.repo.ForDay(ctx, acct.Workspace.ID, s.Today(ctx))
}

// Save creates (id 0) or updates a checklist from its name and its items,
// one per line. Blank lines and repeats are dropped.
func (s *ChecklistService) Save(ctx context.Context, acct domain.Account, id int, name, lines string) (int, error) {
	if !acct.CanManageTeam() {
		return 0, ErrForbidden
	}
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > domain.ChecklistNameMax {
		return 0, ErrChecklistName
	}
	titles := ChecklistLines(lines)
	if len(titles) == 0 || len(titles) > domain.ChecklistItemsMax {
		return 0, ErrChecklistItems
	}
	for _, t := range titles {
		if utf8.RuneCountInString(t) > domain.ChecklistItemMax {
			return 0, ErrChecklistItems
		}
	}
	if id == 0 {
		n, err := s.repo.Count(ctx, acct.Workspace.ID)
		if err != nil {
			return 0, err
		}
		if n >= domain.ChecklistsMax {
			return 0, ErrTooManyLists
		}
	}
	saved, err := s.repo.Save(ctx, acct.Workspace.ID, id, name, titles)
	if errors.Is(err, repository.ErrNotFound) {
		return 0, ErrChecklistMissing
	}
	return saved, err
}

// Archive removes a checklist from the daily view; its history is kept.
func (s *ChecklistService) Archive(ctx context.Context, acct domain.Account, id int) error {
	if !acct.CanManageTeam() {
		return ErrForbidden
	}
	err := s.repo.Archive(ctx, acct.Workspace.ID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrChecklistMissing
	}
	return err
}

// Tick marks an item done (or not) today, recording who did it.
func (s *ChecklistService) Tick(ctx context.Context, acct domain.Account, itemID int, done bool) error {
	if acct.Workspace == nil {
		return ErrNoWorkspace
	}
	who := strings.TrimSpace(acct.User.FullName)
	if who == "" {
		who = acct.User.Email
	}
	if utf8.RuneCountInString(who) > 120 {
		who = string([]rune(who)[:120])
	}
	err := s.repo.SetTick(ctx, acct.Workspace.ID, itemID, s.Today(ctx), done, acct.User.ID, who)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrChecklistMissing
	}
	return err
}

// ChecklistLines splits a textarea into item titles: one per line, spaces
// tidied, bullet marks removed, blanks and repeats dropped.
func ChecklistLines(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		line = bulletMark.ReplaceAllString(strings.TrimSpace(line), "")
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || seen[strings.ToLower(line)] {
			continue
		}
		seen[strings.ToLower(line)] = true
		out = append(out, line)
	}
	return out
}

// bulletMark is a list mark pasted at the start of a line: "- ", "* ",
// "• ", "1. " or a box "[ ]" / "[x]".
var bulletMark = regexp.MustCompile(`^(?:[-*•]|\d{1,2}[.)]|\[[ xX]?\])\s+`)
