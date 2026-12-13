package services

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Handoff errors, shown to the person as a sentence each.
var (
	ErrHandoffNote    = errors.New("write a note of 1 to 280 characters so the next shift knows what to do")
	ErrHandoffDone    = errors.New("that step is already ticked for today, so there is nothing to hand off")
	ErrHandoffMissing = errors.New("that handoff was already resolved")
)

// Hand passes an unfinished checklist step to the next shift, with a note.
// It reports false, without an error, when the step already has an open
// handoff, so a repeated submit is harmless.
func (s *ChecklistService) Hand(ctx context.Context, acct domain.Account, itemID int, note string) (bool, error) {
	if acct.Workspace == nil {
		return false, ErrNoWorkspace
	}
	note = strings.Join(strings.Fields(note), " ")
	if note == "" || utf8.RuneCountInString(note) > domain.HandoffNoteMax {
		return false, ErrHandoffNote
	}
	created, err := s.repo.Handoff(ctx, acct.Workspace.ID, itemID, s.Today(ctx), note, acct.User.ID, actorName(acct))
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return false, ErrChecklistMissing
	case errors.Is(err, repository.ErrAlreadyDone):
		return false, ErrHandoffDone
	}
	return created, err
}

// Handoffs lists the workspace's unresolved handoffs for the whole team.
func (s *ChecklistService) Handoffs(ctx context.Context, acct domain.Account) ([]domain.Handoff, error) {
	if acct.Workspace == nil {
		return nil, ErrNoWorkspace
	}
	return s.repo.OpenHandoffs(ctx, acct.Workspace.ID)
}

// ResolveHandoff marks a handoff as dealt with, recording who did it.
func (s *ChecklistService) ResolveHandoff(ctx context.Context, acct domain.Account, id int) error {
	if acct.Workspace == nil {
		return ErrNoWorkspace
	}
	err := s.repo.ResolveHandoff(ctx, acct.Workspace.ID, id, acct.User.ID, actorName(acct))
	if errors.Is(err, repository.ErrNotFound) {
		return ErrHandoffMissing
	}
	return err
}

// actorName is the name shown on a record: the person's name, else their email.
func actorName(acct domain.Account) string {
	who := strings.TrimSpace(acct.User.FullName)
	if who == "" {
		who = acct.User.Email
	}
	if utf8.RuneCountInString(who) > 120 {
		who = string([]rune(who)[:120])
	}
	return who
}
