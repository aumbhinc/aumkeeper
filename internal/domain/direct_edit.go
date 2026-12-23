package domain

// CanEditDirect is the one capability that lets a person edit their store
// where they see it (Operation Aum Direct Edit Mode, #1225). Today only an
// owner has it: admins, members and store PIN sessions do not. Delegating
// it to staff later is a founder decision and changes only this function.
func CanEditDirect(role string) bool { return role == RoleOwner }
