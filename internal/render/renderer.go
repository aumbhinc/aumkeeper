package render

import (
	"bytes"
	"fmt"
	"html/template"
	"log"
	"net/http"
)

type FormData struct {
	FirstName        string
	MiddleName       string
	LastName         string
	Role             string
	Email            string
	PhoneNumber      string
	Street           string
	City             string
	State            string
	ZipCode          string
	SSN              string
	DependentClaims  string
	Wage             string
	PaymentFrequency string
	Comments         string
}

type RenderData struct {
	Title       string
	Description string
	Page        string

	FormData FormData
	Errors   map[string]string

	// Staff is the directory list for the staffs page.
	Staff []StaffRow
	// StaffUnavailable is set when the list could not be loaded.
	StaffUnavailable bool

	// TimeClock is the view model for the time clock page.
	TimeClock TimeClockView

	// Auth is the view model for the home page form, sign-in pages and
	// workspace setup (onboarding).
	Auth AuthView

	// Account is the signed-in user and workspace (empty in local mode).
	Account AccountBar
	// Welcome is set on the first dashboard visit after onboarding.
	Welcome bool
	// Joined is set on the first dashboard visit after accepting an invite.
	Joined bool

	// Team is the view model for the team page and invitation page.
	Team TeamView
	// Timesheet is the view model for the weekly timesheet page.
	Timesheet TimesheetView
	// Customers is the view model for the customer list and add form.
	Customers CustomersView

	// ProductForm holds submitted values for the add product page.
	ProductForm ProductFormData
	// Products is the catalog list for the products page.
	Products []ProductRow
	// ProductsUnavailable is set when the catalog could not be loaded.
	ProductsUnavailable bool

	// Orders is the view model for the orders list and add order form.
	Orders OrdersView
	// Invoices is the view model for the invoices page.
	Invoices InvoicesView
	// Executive is the view model for the executive report.
	Executive ExecutiveView
	// Ledger is the view model for the ledger page.
	Ledger LedgerView
	// Payroll is the view model for the payroll page.
	Payroll PayrollView
	// Compliance is the view model for the compliance checklist.
	Compliance ComplianceView
	// Settings is the view model for the workspace settings page.
	Settings SettingsView
}

// ComplianceView is everything the compliance page renders.
type ComplianceView struct {
	Unavailable bool
	Checks      []ComplianceRow
	Open        int // failing checks
	Passed      int
}

// ComplianceRow is one checklist item.
type ComplianceRow struct {
	Area     string
	Severity string
	Title    string
	Fix      string
	Link     string
	Count    int
	Examples []string
	More     int // affected beyond the examples
}

// PayrollView is everything the payroll page renders.
type PayrollView struct {
	Unavailable bool
	Notice      string
	Error       string

	Runs []PayRunRow
	// Detail is the selected saved run, or a preview of a new one.
	Detail *PayRunDetail

	// New pay run form.
	Starts []PayStartOption
	Weeks  int
}

// PayStartOption is a Monday to start a pay run on.
type PayStartOption struct {
	Value    string // YYYY-MM-DD
	Label    string // e.g. "Nov 23 – Nov 29"
	Selected bool
}

// PayRunRow is one saved pay run in the list.
type PayRunRow struct {
	ID     int
	Period string
	Status string
	Total  float64
	Active bool
}

// PayRunDetail is a saved pay run or a preview.
type PayRunDetail struct {
	ID      int // 0 for a preview
	Period  string
	Status  string
	PaidOn  string
	Total   float64
	Lines   []PayLineRow
	Draft   bool
	Preview bool
	// Preview only: the form values to save it, and what blocks saving.
	Start      string
	Weeks      int
	CanSave    bool
	Blocker    string
	OpenShifts []string
}

// PayLineRow is one staff member's pay.
type PayLineRow struct {
	Name     string
	PayType  string
	Rate     float64
	Regular  string // hours, e.g. "38.50"
	Overtime string
	Gross    float64
	Note     string
}

// LedgerView is everything the ledger page renders.
type LedgerView struct {
	Unavailable bool
	Notice      string
	Error       string

	From, To string // YYYY-MM-DD
	Label    string
	Presets  []ReportPreset
	CSVURL   string

	Income, Expenses, Net float64
	IncomeByCategory      []RankRow
	ExpenseByCategory     []RankRow
	Entries               []LedgerRow

	// Add entry form.
	Form              LedgerForm
	IncomeCategories  []string
	ExpenseCategories []string
}

// LedgerRow is one ledger line.
type LedgerRow struct {
	ID          int // manual entries only; 0 for paid invoices
	Date        string
	Kind        string
	Category    string
	Description string
	Amount      float64
	InvoiceID   int
	InvoiceCode string
	// PayrollRunID is set for paid pay runs.
	PayrollRunID int
}

// LedgerForm holds the add entry form's values.
type LedgerForm struct {
	Kind        string
	Date        string
	Category    string
	Description string
	Amount      string
}

// ExecutiveView is everything the executive report renders.
type ExecutiveView struct {
	Unavailable bool
	Error       string

	// Range: From / To as YYYY-MM-DD for the form, Label for display.
	From, To string
	Label    string
	Presets  []ReportPreset

	Orders       int
	Sales        float64
	AverageOrder float64
	Invoiced     float64
	Collected    float64
	Outstanding  float64
	Overdue      float64
	OverdueCount int

	Days []DayBar
	// AxisStart / AxisEnd label the chart's first and last day.
	AxisStart, AxisEnd string

	TopProducts  []RankRow
	TopCustomers []RankRow
	LowStock     []LowStockRow

	StaffHours  string // e.g. "312.5"
	ActiveStaff int
}

// ReportPreset is a quick date-range link, e.g. "Last month".
type ReportPreset struct {
	Label  string
	URL    string
	Active bool
}

// DayBar is one day in the sales chart; Pct is its height (0-100).
type DayBar struct {
	Label  string // e.g. "Dec 6"
	Amount float64
	Pct    int
}

// RankRow is one entry in a top-5 list; Pct is the bar width (0-100).
type RankRow struct {
	Name     string
	Quantity int
	Amount   float64
	Pct      int
}

// LowStockRow is a product at or below its reorder level.
type LowStockRow struct {
	Name    string
	SKU     string
	Unit    string
	Stock   int
	Reorder int
}

// InvoicesView is everything the invoices page renders.
type InvoicesView struct {
	Rows []InvoiceRow
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID is the invoice shown in the detail panel.
	SelectedID int
	// Notice / Error are one-line messages from the last action.
	Notice string
	Error  string
	// Business is the workspace name printed on invoices, and
	// BusinessLines its address and contact details.
	Business      string
	BusinessLines []string
	// Outstanding is the total of unpaid invoices; Overdue of those past due.
	Outstanding float64
	Overdue     float64
}

// InvoiceRow is one invoice in the list and detail panel.
type InvoiceRow struct {
	ID        int
	Code      string // e.g. "INV-0007"
	OrderID   int
	OrderCode string
	Customer  string
	// BillTo is the customer's company, address and contact lines.
	BillTo    []string
	IssueDate string
	DueDate   string
	PaidOn    string
	Amount    float64
	// Status is unpaid, overdue, paid or void.
	Status string
	// Open invoices can be marked paid or voided.
	Open  bool
	Items []OrderItemRow
	Notes string
}

// OrdersView is everything the orders list and add order pages render.
type OrdersView struct {
	Rows []OrderRow
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID is the order shown in the detail panel.
	SelectedID int
	// Notice / Error are one-line messages from the last action.
	Notice string
	Error  string

	// Add order form.
	Form      OrderForm
	Customers []OrderOption
	Products  []OrderOption
}

// OrderRow is one order in the list and detail panel.
type OrderRow struct {
	ID        int
	Code      string // e.g. "ORD-0042"
	Customer  string
	Date      string // e.g. "Dec 6, 2026"
	Status    string
	Total     float64
	ItemCount int
	Items     []OrderItemRow
	Notes     string
	// Open orders can be marked fulfilled or cancelled.
	Open bool
	// InvoiceID / InvoiceCode are set when the order has an invoice.
	InvoiceID   int
	InvoiceCode string
}

// OrderItemRow is one product line of an order.
type OrderItemRow struct {
	SKU       string
	Name      string
	Quantity  int
	UnitPrice float64
	LineTotal float64
}

// OrderForm holds the add order form's values.
type OrderForm struct {
	CustomerID int
	OrderDate  string // YYYY-MM-DD
	Notes      string
	Lines      []OrderLine
}

// OrderLine is one product row in the add order form.
type OrderLine struct {
	ProductID int
	Quantity  string
}

// OrderOption is a customer or product choice in the add order form.
type OrderOption struct {
	ID    int
	Label string
	// Products only: price and stock, for the form's running total.
	Price float64
	Stock int
}

// ProductFormData holds the raw (string) values of the add product form so
// they can be shown again after a validation error.
type ProductFormData struct {
	SKU           string
	Name          string
	Description   string
	Category      string
	Unit          string
	Price         string
	Cost          string
	StockQuantity string
	ReorderLevel  string
	Status        string
}

// ProductRow is the view model for one catalog entry.
type ProductRow struct {
	ID            int
	SKU           string
	Name          string
	Category      string
	Unit          string
	Price         float64
	StockQuantity int
	Status        string
	LowStock      bool
}

// CustomersView is everything the customer list and add customer pages render.
type CustomersView struct {
	Rows []CustomerRow
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID is the customer shown in the detail panel.
	SelectedID int
	// Notice is a one-line message, e.g. after adding a customer.
	Notice string
	// Form keeps the add form's values after an error.
	Form CustomerForm
}

// CustomerRow is one customer in the list and detail panel.
type CustomerRow struct {
	ID      int
	Name    string
	Company string
	Email   string
	Phone   string
	Address string // multi-line, e.g. "1 Main St\nAustin, Texas 78701"
	Notes   string
	Status  string
	Since   string // e.g. "Dec 6, 2026"
}

// CustomerForm holds the add customer form's values.
type CustomerForm struct {
	FirstName   string
	LastName    string
	Company     string
	Email       string
	PhoneNumber string
	Street      string
	City        string
	State       string
	ZipCode     string
	Notes       string
}

// TeamView is everything the team and invitation pages render.
type TeamView struct {
	Notice string
	Error  string

	Members   []TeamMember
	Invites   []TeamInvite
	CanManage bool
	// IsOwner can invite and cancel admins; admins only members.
	IsOwner bool
	Roles   []string
	// Values to keep in the invite form after an error.
	InviteEmail string
	InviteRole  string

	// Accept page.
	Token         string
	WorkspaceName string
	InvitedEmail  string
	InvitedRole   string
	InvitedBy     string
}

type TeamMember struct {
	Name  string
	Email string
	Role  string
	You   bool
}

type TeamInvite struct {
	ID        int
	Email     string
	Role      string
	InvitedBy string
	ExpiresOn string // e.g. "Dec 13"
}

// AccountBar identifies the signed-in user on app pages.
type AccountBar struct {
	Email         string
	FirstName     string
	WorkspaceName string
}

// AuthView is everything the sign-in and onboarding pages render.
type AuthView struct {
	// Notice / Error are one-line messages for the page.
	Notice string
	Error  string
	// Email is the address a sign-in link was sent to.
	Email string
	// Token is the sign-in link token on the confirm page.
	Token string
	// UserEmail is the signed-in user's address.
	UserEmail string

	Workspace WorkspaceForm
	// Choices for the workspace setup selects.
	Industries []string
	TeamSizes  []string
	States     []string
}

// WorkspaceForm holds the workspace setup form's values.
type WorkspaceForm struct {
	FullName     string
	BusinessName string
	Industry     string
	TeamSize     string
	State        string
}

// TimesheetView is everything the weekly timesheet page renders.
type TimesheetView struct {
	Unavailable bool
	Range       string    // e.g. "Dec 7 – Dec 13, 2026"
	Timezone    string    // e.g. "America/Chicago"
	Days        [7]string // e.g. "Mon 7"
	PrevWeek    string    // YYYY-MM-DD of the previous Monday
	NextWeek    string
	ThisWeek    string
	CSVURL      string
	Rows        []TimesheetRowView
	DayTotals   [7]string
	Total       string
	Overtime    string
	AnyOpen     bool
}

// TimesheetRowView is one staff member's week, hours as "7.50".
type TimesheetRowView struct {
	Name     string
	Daily    [7]string
	Total    string
	Overtime string
	Open     bool
}

// TimeClockView is everything the time clock page renders.
type TimeClockView struct {
	Staff  []TimeClockRow
	Recent []TimeClockLog
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID preselects a staff member (after a clock action).
	SelectedID int
	// Notice / Error are one-line messages from the last action.
	Notice string
	Error  string
}

// TimeClockRow is one staff member on the time clock board.
type TimeClockRow struct {
	ID      int
	Name    string
	Role    string
	OnClock bool
	// SinceISO is the open shift's clock-in time (RFC 3339, UTC) when OnClock.
	SinceISO string
}

// TimeClockLog is one shift in the activity log.
type TimeClockLog struct {
	Name     string
	InISO    string
	OutISO   string // empty while the shift is open
	Duration string // e.g. "7h 32m"; empty while open
}

// StaffRow is the view model for one staff directory entry.
type StaffRow struct {
	ID     int
	Name   string
	Role   string
	Status string
}

type Renderer struct {
	Tmpl  *template.Template
	Debug bool
}

func NewRenderer(t *template.Template, debug bool) *Renderer {
	return &Renderer{
		Tmpl:  t,
		Debug: debug,
	}
}

func (r *Renderer) Render(w http.ResponseWriter, page string, data *RenderData) {
	r.RenderStatus(w, http.StatusOK, page, data)
}

// RenderStatus renders a page with the given HTTP status code.
func (r *Renderer) RenderStatus(w http.ResponseWriter, status int, page string, data *RenderData) {
	if r == nil || r.Tmpl == nil {
		http.Error(w, "renderer not initialized", http.StatusInternalServerError)
		return
	}

	if data == nil {
		data = &RenderData{}
	}

	if data.Errors == nil {
		data.Errors = map[string]string{}
	}

	if r.Debug {
		log.Println("RENDER START:", page)
	}

	t := r.Tmpl.Lookup(page)
	if t == nil {
		http.Error(w, fmt.Sprintf("template not found: %s", page), http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer

	if err := t.Execute(&buf, data); err != nil {
		http.Error(w, "template execution error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

func (r *Renderer) OK(w http.ResponseWriter, page string, data *RenderData) {
	r.Render(w, page, data)
}

// SettingsView is everything the workspace settings page renders.
type SettingsView struct {
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// CanEdit is set for owners and admins; others see the values only.
	CanEdit bool
	Notice  string
	Form    SettingsForm

	Industries []string
	TeamSizes  []string
	States     []string
}

// SettingsForm holds the settings form's values.
type SettingsForm struct {
	Name, Industry, TeamSize             string
	Street, City, State, ZipCode         string
	PhoneNumber, Email, InvoiceTermsDays string
}
