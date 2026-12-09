package render

type AuditView struct {
	Rows  []AuditRow
	Next  string
	Older bool
}

type AuditRow struct {
	At, Actor, Subject, Action, Fields string
	ID                                 int64
}
