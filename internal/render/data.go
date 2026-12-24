package render

// DataView is the "Your data" page (/data): export everything, or delete
// the business (#62).
type DataView struct {
	Error             string
	Notice            string
	TimeZone          string
	EffectiveTimeZone string
	Unavailable       bool
	CanExport         bool // owners and admins
	CanDelete         bool // the owner
	// CanExportPayroll: the download holds pay rates and payroll runs.
	CanExportPayroll bool
	// PlanActive: a paid plan is running, so it must be cancelled first.
	PlanActive bool
	Business   string
}
