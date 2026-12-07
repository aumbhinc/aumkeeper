package domain

import "time"

// Customer is someone a workspace's business sells to: a person, a
// company, or a contact person at a company.
type Customer struct {
	ID          int
	WorkspaceID int

	FirstName string
	LastName  string
	Company   string

	Email       string
	PhoneNumber string

	Street  string
	City    string
	State   string
	ZipCode string

	Notes  string
	Status string

	CreatedAt time.Time
	UpdatedAt time.Time
}
