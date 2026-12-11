package domain

import "time"

// StoreDevice is a browser set up as a store login screen.
type StoreDevice struct {
	ID          int
	WorkspaceID int
	Name        string
	CreatedAt   time.Time
	LastUsedAt  *time.Time
	LockedUntil *time.Time
}

// StorePINStaff is one active staff member and whether they have a PIN.
type StorePINStaff struct {
	ID     int
	Name   string
	HasPIN bool
}
