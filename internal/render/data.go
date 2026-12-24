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

	// Country, Money and Countries are the country section (#1341), shown
	// once there is a choice or the business is outside the default
	// country. Countries is empty when this person can't change it.
	Country     string // ISO code
	CountryName string
	Money       string // "Nepalese rupee (Rs)"
	ShowCountry bool
	Countries   []CountryChoice
	// CurrencyFixed: the business holds amounts, so its currency can't
	// change any more.
	CurrencyFixed bool
	FixedBy       []string // what fixes it: "invoices"
	// MustReprice: the business has prices, so moving it means entering
	// every price again (#1530).
	MustReprice bool
}
