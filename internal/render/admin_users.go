package render

// AdminUsersView is AumKeeper staff's list of everyone (/admin/users).
type AdminUsersView struct {
	Search         string
	Error          string
	Users          []AdminUserRow
	Previous, Next string // page links, "" when there is none
}

type AdminUserRow struct {
	Email, Name, Business, Role, Stage, Joined string
	SignedIn                                   bool
}
