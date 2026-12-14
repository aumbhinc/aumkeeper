package assistant

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WorkplaceProposal describes an intended task, not an executable command.
// No browser navigation, file access, shell execution or communication occurs.
type WorkplaceProposal struct {
	Capability string
	Purpose    string
}

// ValidateWorkplaceProposal checks the proposal envelope only. Execution
// requires a separately authorized, tenant-scoped capability and target.
func ValidateWorkplaceProposal(p WorkplaceProposal) error {
	switch p.Capability {
	case "browser", "computer", "files", "communications":
	default:
		return errors.New("assistant: unknown workplace capability")
	}
	if !utf8.ValidString(p.Purpose) || strings.TrimSpace(p.Purpose) == "" || utf8.RuneCountInString(p.Purpose) > 1000 {
		return errors.New("assistant: invalid workplace purpose")
	}
	for _, r := range p.Purpose {
		if unicode.IsControl(r) {
			return errors.New("assistant: invalid workplace purpose")
		}
	}
	return nil
}
