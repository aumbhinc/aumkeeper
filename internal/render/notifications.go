package render

// NotificationsView is the daily digest settings page (/notifications).
type NotificationsView struct {
	Notice, Error string
	// CanManage: owners and admins get the digest; members don't.
	CanManage bool
	// Unavailable: no database, or settings couldn't be loaded.
	Unavailable bool
	// MailOn: the server can send email at all.
	MailOn                 bool
	Tasks, Stock, Invoices bool
}
