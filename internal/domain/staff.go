package domain

import "time"

// Staff is the core workforce entity in AumKeeper ERP.
// It represents a full employee record used across:
// - onboarding
// - payroll
// - scheduling
// - execution tracking
type Staff struct {
	ID           int
	WorkspaceID  int
	EmployeeCode string

	// Identity
	FirstName  string
	MiddleName string
	LastName   string

	// Job
	Role string

	// Contact
	Email       string
	PhoneNumber string

	// Address
	Street  string
	City    string
	State   string
	ZipCode string

	// Compliance / Payroll
	//
	TaxFileStatus    string
	DependentClaims  int
	Wage             float64
	PaymentFrequency string

	// Internal
	Comments string
	Status   string

	// RequestKey is the add form's one-time key. CreateStaff mixes in what
	// was typed, so an exact repeat finds the first record.
	RequestKey string

	// PayMissing is set by List when no wage or pay frequency is saved. It
	// says nothing about the amount; only show it to people who manage pay.
	PayMissing bool

	// UserID is the login linked to this record, set by List; 0 for none.
	UserID int

	// CanSignIn is set by List when they are a member of the business now,
	// by login or by email; Invited when an invitation is waiting.
	CanSignIn bool
	Invited   bool

	// System timestamps
	CreatedAt time.Time
	UpdatedAt time.Time

	// OpenedVersion is the UpdatedAt an edit form was opened with. When it
	// is set, a save made since then is kept and this one refused (#1545).
	OpenedVersion time.Time
}
