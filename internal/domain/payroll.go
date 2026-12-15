package domain

import "time"

// Pay run statuses.
const (
	PayrollDraft = "draft"
	PayrollPaid  = "paid"
)

// Pay types on a payroll line.
const (
	PayHourly   = "hourly"
	PaySalaried = "salaried"
)

// PayrollRun is gross pay for whole weeks, PeriodStart (a Monday) through
// PeriodEnd (a Sunday), both date-only.
type PayrollRun struct {
	ID          int
	WorkspaceID int
	PeriodStart time.Time
	PeriodEnd   time.Time
	Status      string
	PaidOn      time.Time // zero unless paid
	TotalGross  float64
	Lines       []PayrollLine
	CreatedAt   time.Time
	// HoursStamp is set by Save from the shifts the lines were computed
	// from; Create refuses the run if they changed (#541). Not stored.
	HoursStamp string
}

// Weeks is the number of weeks the run covers.
func (r PayrollRun) Weeks() int {
	return int(r.PeriodEnd.Sub(r.PeriodStart).Hours()/24+1) / 7
}

// PayrollLine is one staff member's pay in a run.
type PayrollLine struct {
	StaffID       int
	Name          string
	PayType       string
	Rate          float64 // hourly rate, or weekly amount for salaried
	RegularHours  float64
	OvertimeHours float64
	Gross         float64
	Note          string // e.g. "No wage set"
}

// StaffPay is a staff member's pay settings.
type StaffPay struct {
	ID        int
	Name      string
	Status    string
	Wage      float64
	Frequency string // hourly, weekly, biweekly, monthly, salary
}
