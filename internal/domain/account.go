package domain

import (
	"time"

	"aumkeeper/internal/currency"
)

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
	ID       int
	Name     string
	Industry string
	TeamSize string
	State    string
	TimeZone string
	// Country and Currency are ISO codes ("US", "USD"), described in
	// internal/currency. Every amount the business has is in Currency.
	Country  string
	Currency string
	// TaxName and TaxNumber are what the owner calls the tax on sales and
	// their registration number (#1339), both "" until set. Read them
	// through Tax, which knows the country's usual name.
	TaxName   string
	TaxNumber string
	// SaleTax is the rate and whether prices include it, now. An order
	// keeps its own.
	SaleTax SaleTax
	// PurchaseTax is how tax on purchases is treated now (#1538), one of the
	// PurchaseTax constants. It is read with the signed-in account only.
	PurchaseTax string
	CreatedBy   int
	// RequireTwoFactor means the owner and admins must use two-factor
	// sign-in to open this business (#468).
	RequireTwoFactor bool
	CreatedAt        time.Time

	// Subscription is the workspace's plan and billing state.
	Subscription Subscription
}

// Tax is how the business names its tax and its registration number.
func (w Workspace) Tax() currency.Tax { return currency.TaxFor(w.Country, w.TaxName, w.TaxNumber) }

// Workspace member roles.
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// Account is a signed-in user and their workspace (nil until onboarding
// is finished). Role is their role in that workspace.
type Account struct {
	User      User
	Workspace *Workspace
	Role      string
	// FinanceAllowed is whether an owner has let this person change the
	// financial settings. Read it through CanChangeFinance.
	FinanceAllowed bool
	// StoreStaffID is set when a staff member signed in with their PIN on
	// a store device. User then has no ID; it carries their name only, and
	// the session reaches My Day and their own tasks, nothing else.
	StoreStaffID int
	// Entitlement is what the workspace may use now, set once per request
	// by handlers.WithEntitlement for pages that offer paid features. Nil
	// means it was not read (or could not be), so nothing paid is offered.
	Entitlement *Entitlement
	// TwoFactorOn is whether the person has turned on two-factor sign-in.
	TwoFactorOn bool
	// SecondFactorPending is set while a session waits for the person's
	// authenticator code. Such a session opens no business page.
	SecondFactorPending bool
	// PlatformAdmin is set when the person's sign-in email is one of
	// AumKeeper's own staff addresses (ADMIN_EMAILS). It is not a workspace
	// role. It decides what a page offers and where someone with no
	// business lands; every staff page still checks the address itself on
	// each request.
	PlatformAdmin bool
}

// NeedsTwoFactorSetup reports whether the business requires two-factor
// sign-in of this person (its owner and admins) and they haven't set it up.
func (a Account) NeedsTwoFactorSetup() bool {
	return a.Workspace != nil && a.Workspace.RequireTwoFactor && !a.TwoFactorOn &&
		!a.IsStore() && (a.Role == RoleOwner || a.Role == RoleAdmin)
}

// AllowsAum reports whether pages may offer Aum to this account (#761).
// It fails closed: an entitlement that was not read allows nothing.
func (a Account) AllowsAum() bool {
	return a.Entitlement != nil && a.Entitlement.Allows(FeatureAum)
}

// IsStore reports whether this is a PIN sign-in on a store device.
func (a Account) IsStore() bool { return a.StoreStaffID != 0 }

// CanGiveDiscounts reports whether the account may give discounts and sell
// without sales tax at the point of sale.
func (a Account) CanGiveDiscounts() bool { return a.CanManageTeam() }

// CanChangeFinance reports whether the account may see and change the
// financial settings, the sales tax rate included (#1535): an owner always,
// an admin once an owner has allowed them. The repository checks it again
// when it saves.
func (a Account) CanChangeFinance() bool {
	return a.Workspace != nil && !a.IsStore() &&
		(a.Role == RoleOwner || (a.Role == RoleAdmin && a.FinanceAllowed))
}

// CanManageTeam reports whether the account may invite and remove people.
func (a Account) CanManageTeam() bool {
	return a.Workspace != nil && (a.Role == RoleOwner || a.Role == RoleAdmin)
}

// CanManagePay reports whether the account may see wages, dependents and
// payroll. Members can see staff records but not what anyone is paid.
func (a Account) CanManagePay() bool { return a.CanManageTeam() }

// Member is a person in a workspace.
type Member struct {
	UserID   int
	Email    string
	FullName string
	Role     string
	JoinedAt time.Time
	// Finance is whether an owner let this admin change financial settings.
	Finance bool
}

// Invitation is a pending invite to join a workspace.
type Invitation struct {
	ID          int
	WorkspaceID int
	Email       string
	Role        string
	InvitedBy   string // inviter's name or email, for display
	ExpiresAt   time.Time
	CreatedAt   time.Time
}
