// Package conversation saves Ask Aum conversations per person and business
// (#903). A conversation belongs to one person in one business: every
// read, write and delete is scoped by both, and a request for anyone
// else's conversation is answered as if it did not exist. Conversations
// go with the person's membership and are purged after a period without
// activity.
//
// This package is storage only; the Ask Aum handlers decide when to save.
package conversation

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits. The database enforces the text sizes too.
const (
	// MaxTitleChars is the longest title; longer ones are cut.
	MaxTitleChars = 120
	// MaxBodyChars is the longest message.
	MaxBodyChars = 12000
	// MaxMessages is the most messages one conversation keeps.
	MaxMessages = 200
	// MaxConversations is the most conversations one person keeps in one
	// business.
	MaxConversations = 200
	// DefaultListLimit and MaxListLimit bound List.
	DefaultListLimit = 50
	MaxListLimit     = 200
	// DefaultRetention is how long a conversation is kept after its last
	// activity.
	DefaultRetention = 90 * 24 * time.Hour
	// DefaultPurgeBatch is how many conversations one purge call removes at
	// most, so one run never holds a long lock.
	DefaultPurgeBatch = 500
)

var (
	// ErrNotFound: no such conversation for this person in this business.
	ErrNotFound = errors.New("conversation: not found")
	// ErrDenied: the person is not a member of the business.
	ErrDenied = errors.New("conversation: not a member of this business")
	// ErrInvalid: an empty, too long or malformed message, or an unknown role.
	ErrInvalid = errors.New("conversation: invalid message")
	// ErrFull: the conversation, or the person's set of conversations, is at
	// its limit. Delete older ones to make room.
	ErrFull = errors.New("conversation: limit reached")
)

// Person is whose conversations these are: a person in one business. Both
// come from the signed-in session, never from the request.
type Person struct {
	WorkspaceID int
	UserID      int
}

func (p Person) valid() bool { return p.WorkspaceID > 0 && p.UserID > 0 }

// Role is who wrote a message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Conversation is one saved conversation, without its messages.
type Conversation struct {
	ID             int64
	WorkspaceID    int
	UserID         int
	Title          string
	Messages       int // how many messages it holds
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastActivityAt time.Time
}

// Message is one turn of a conversation.
type Message struct {
	ID             int64
	ConversationID int64
	Role           Role
	Body           string
	CreatedAt      time.Time
}

// cleanTitle trims a title and cuts it to MaxTitleChars characters. A
// title that is not valid text is dropped.
func cleanTitle(s string) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return ""
	}
	if utf8.RuneCountInString(s) > MaxTitleChars {
		s = strings.TrimSpace(string([]rune(s)[:MaxTitleChars]))
	}
	return s
}

// checkMessage validates a message before it is stored.
func checkMessage(role Role, body string) error {
	if role != RoleUser && role != RoleAssistant {
		return ErrInvalid
	}
	if strings.TrimSpace(body) == "" || !utf8.ValidString(body) || strings.ContainsRune(body, 0) ||
		utf8.RuneCountInString(body) > MaxBodyChars {
		return ErrInvalid
	}
	return nil
}
