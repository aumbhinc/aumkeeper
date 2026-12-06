package domain

import "time"

// User is a person who signs in to AumKeeper (an account owner or admin).
// It is separate from Staff, which are employee records a business manages.
type User struct {
	ID              int
	Email           string
	FullName        string
	EmailVerifiedAt *time.Time
	CreatedAt       time.Time
}

// Workspace is one business using AumKeeper.
type Workspace struct {
	ID        int
	Name      string
	Industry  string
	TeamSize  string
	State     string
	CreatedBy int
	CreatedAt time.Time
}

// Account is a signed-in user and their workspace (nil until onboarding
// is finished).
type Account struct {
	User      User
	Workspace *Workspace
}
