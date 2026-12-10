package domain

import "time"

// AdminUsersPerPage is how many people the admin users page lists at once.
const AdminUsersPerPage = 50

// AdminUser is one person who has signed in or asked to, with the business
// they belong to. Only AumKeeper staff (ADMIN_EMAILS) see it.
type AdminUser struct {
	Email     string
	FullName  string
	Verified  bool // has signed in at least once
	CreatedAt time.Time

	// Business and Role are empty for people with no business.
	Business string
	Role     string
	Sub      Subscription
}
