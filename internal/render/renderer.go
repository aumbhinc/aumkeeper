package render

import (
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"bytes"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"strings"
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
	DependentClaims  string
	Wage             string
	PaymentFrequency string
	Comments         string
	Status           string
	// Version is when the staff member was last saved, as the form was
	// opened, so a stale save is refused (#1545). Empty when adding.
	Version string
	// Typed is what a refused stale save had that differs from the latest
	// version shown in the form.
	Typed []TypedValue
}

// TypedValue is one form field's label and value.
type TypedValue struct{ Label, Value string }

// StaffFormView is the add / edit staff page's extra state.
type StaffFormView struct {
	// Editing is set on /staffs/{id}/edit; otherwise the page adds staff.
	Editing      bool
	ID           int
	EmployeeCode string
	// Action is where the form posts.
	Action string
	// CanDelete is set for owners and admins on the edit page.
	CanDelete bool
	// PhotoURL is where the profile photo is shown and changed; set only
	// for owners and admins on the edit page.
	PhotoURL string
	// CanPay is set for owners and admins: only they see wages and dependents.
	CanPay bool
	// FormKey is the add form's one-time key, so a double tap adds one
	// person. Added is set after "Save and add another".
	FormKey string
	Added   bool
	// Choices for the selects.
	States      []string
	Frequencies []Option
}

// Option is one choice in a select.
type Option struct {
	Value, Label string
}

type RenderData struct {
	Title       string
	Description string
	Page        string

	// Store is the store login PIN pad, change-PIN and setup pages.
	Store *StoreView
	// Schedule is the staff schedule (week of shifts).
	Schedule *ScheduleView
	// ScheduleRules is the open hours and rules page.
	ScheduleRules *ScheduleRulesView

	FormData FormData
	Errors   map[string]string
	// StaffForm is the add / edit staff page's extra state.
	StaffForm StaffFormView
	// StaffNotice is a one-line message on the staff list (after a save);
	// StaffError is one after a failed action.
	StaffNotice  string
	StaffError   string
	StaffSummary StaffSummary
	// StaffCanManage is set for owners and admins.
	StaffCanManage bool

	// Staff is the directory list for the staffs page.
	Staff []StaffRow
	// StaffUnavailable is set when the list could not be loaded.
	StaffUnavailable bool

	// TimeClock is the view model for the time clock page.
	TimeClock TimeClockView

	// Auth is the view model for the home page form, sign-in pages and
	// workspace setup (onboarding).
	Auth AuthView

	// Feature is the content of a public feature page (/features/{module}).
	Feature FeaturePage
	// BusinessPlan is the free business plan tool.
	BusinessPlan *BusinessPlanView
	// Ingredients is what a made-to-order dish uses (/products/{id}/ingredients).
	Ingredients IngredientsView
	// StaffBulk is the page that adds many staff at once (/staffs/import).
	StaffBulk StaffBulkView
	// ListImport adds many tasks, customers or orders at once.
	ListImport ListImportView
	// Imported is drafts and past orders from Shopify (/draft-orders).
	Imported ImportedOrdersView
	// BulkEdit changes many existing records at once (/bulk-edit/{kind}).
	BulkEdit BulkEditView
	// ImportProducts is the spreadsheet product import (/products/import).
	ImportProducts ImportProductsView
	// RegisterReport reads another register's report (/register-report).
	RegisterReport RegisterReportView
	// ImportFile is one uploaded product file (/products/import/{id}).
	ImportFile ImportFileView
	// RegisterKept is the kept register reports (/register-report/kept).
	RegisterKept RegisterKeptView
	// Margin is the free profit margin calculator.
	Margin *MarginView
	// PlanProfit is the free plan profitability calculator (#625).
	PlanProfit *PlanProfitView
	// Help is the public help page (/help).
	Help                   HelpView
	FounderDirectAvailable bool

	// Account is the signed-in user and workspace (empty in local mode).
	Account AccountBar
	// Welcome is set on the first dashboard visit after onboarding.
	Welcome bool
	// Joined is set on the first dashboard visit after accepting an invite.
	Joined bool
	// ReviewBusiness shows the owner of a claimed business a link to review
	// prices and turn on online ordering (#870).
	ReviewBusiness bool

	// Team is the view model for the team page and invitation page.
	Team TeamView
	// Notifications is the daily digest settings page.
	Notifications NotificationsView
	// AumSessions is the Aum sessions page (#950).
	AumSessions AumSessionsView
	// TwoFactor is the two-factor sign-in settings and code pages (#468).
	TwoFactor TwoFactorView
	// BusinessSettings is the financial settings page and its summary (#1535).
	BusinessSettings BusinessSettingsView
	// TaxCategories is the page of products taxed differently, TaxReport the
	// tax collected at each rate, and ProductTaxes the choices on the add
	// product form, nil for a business with no categories (#1536).
	TaxCategories TaxCategoriesView
	TaxReport     TaxReportView
	ProductTaxes  []TaxChoice
	// YourData is the export and delete page.
	YourData DataView
	// BusinessImport is the page that brings every list in (#1707).
	BusinessImport BusinessImportView
	Audit          AuditView
	CashDrawer     CashDrawerView
	// CashOpening is the opening cash adjustment page (#831).
	CashOpening CashOpeningView
	// TrialBalance is the trial balance page (#585).
	TrialBalance TrialBalanceView
	// OrderFind is the order lookup (/orders/find); OrderTimeline is one
	// order's history (/orders/{id}/timeline).
	OrderFind     OrderFindView
	OrderTimeline OrderTimelineView
	PickupQueue   PickupQueueView
	// PickupReview lists online pickup orders whose stock, money and stage
	// records disagree (#527).
	PickupReview PickupReviewView
	// StockCount is the shelf count pages (#432).
	StockCount StockCountView
	// Purchasing is suppliers, purchase orders, receiving, bills and
	// supplier payments (#538).
	Purchasing PurchasingView
	// SupplierList and Supplier are the supplier pages (#1731).
	SupplierList SupplierListView
	Supplier     SupplierPageView
	// Payables is what is owed to suppliers, and one supplier's statement
	// (#1732).
	Payables PayablesView
	// PurchaseBuy records a delivery and its invoice in one step (#1733).
	PurchaseBuy PurchaseBuyView
	// PricingCheck is the three pricing checks (#386).
	PricingCheck PricingCheckView
	// PlanTasks is the confirmation page for a saved business plan (#413).
	PlanTasks PlanTasksView
	// Timesheet is the view model for the weekly timesheet page.
	Timesheet TimesheetView
	// ShiftReview lists a week's shifts for a manager to check (#428).
	ShiftReview ShiftReviewView
	// StaffReview is the weekly staff review for managers (#430).
	StaffReview StaffReviewView
	// Launch is the seven-day launch guide (#387).
	Launch LaunchView
	// Support is the support cases pages (#460).
	Support SupportView
	// FoodCosts is the Food cost & accounting page (#1540).
	FoodCosts FoodCostsView
	// Targets is the targets page (#465).
	Targets TargetsView

	// Advice and Brief are the owner's recommendations and brief (#1467).
	Advice AdviceView
	Brief  BriefView
	// ShiftEdit corrects one shift or adds a missed one (#428).
	ShiftEdit ShiftEditView
	// Customers is the view model for the customer list and add form.
	Customers CustomersView
	// CustomerDocs is a customer's documents page, or the customer's
	// upload page from a request link.
	CustomerDocs *CustomerDocsView
	// CustomerStatement is a customer's account statement.
	CustomerStatement *CustomerStatementView
	// CustomerMerge is the duplicate review and merge pages (#437).
	CustomerMerge CustomerMergeView
	// Billing is the view model for the billing page.
	Billing BillingView
	// BillingAdmin is the view model for AumKeeper staff's order list.
	BillingAdmin BillingAdminView

	// PricingNotice is the view model for AumKeeper staff's pricing notice page.
	PricingNotice PricingNoticeView
	// CleanSlate is AumKeeper staff's inventory and removal page (#1116).
	CleanSlate CleanSlateView
	// Dashboard is the view model for the dashboard.
	Dashboard DashboardView
	// Tasks is the view model for the task pages.
	Tasks TasksView
	// Performance is the view model for the staff performance pages.
	Performance PerformanceView
	// FeedbackAdmin is the view model for the team's feedback inbox.
	FeedbackAdmin FeedbackAdminView

	// AdminOverview is AumKeeper staff's view of every business (/admin).
	AdminOverview AdminOverviewView
	// AdminUsers is AumKeeper staff's list of everyone (/admin/users).
	AdminUsers AdminUsersView

	// ProductForm holds submitted values for the add product page.
	ProductForm     ProductFormData
	ProductFromSale bool
	ProductPhotoAI  bool
	// Products is the catalog list for the products page.
	Products []ProductRow
	// ProductsUnavailable is set when the catalog could not be loaded.
	ProductsUnavailable bool
	// ProductsNotice and ProductsError are one-line messages on the
	// products page, e.g. after uploading a picture.
	ProductsNotice string
	ProductsError  string
	// Photograph is the walk through products without a picture (#1670).
	Photograph PhotographView
	// ProductsSummary totals the catalog for the products page.
	ProductsSummary ProductsSummary
	// ProductsPaged is set for a large catalog: Products is only its first
	// page, and the page asks /products/rows for the rest (#1391).
	ProductsPaged bool
	// ProductsFound is how many products match, and ProductsNext where the
	// next page starts (0 when there is none).
	ProductsFound, ProductsNext int
	// ProductsCanSeeCost is set for owners and admins: cost, margin and
	// stock value are shown only to them.
	ProductsCanSeeCost bool
	// ProductDetail is the product page (/products/{id}).
	ProductDetail ProductDetailView
	// MyDay is the My day page.
	MyDay MyDayView
	// Checklists is the daily checklist progress and management page (/checklists).
	Checklists ChecklistsView
	// RoutineImport is what a spreadsheet of routines would add (#1427).
	RoutineImport RoutineImportView
	// Routines is the routines setup page, and Round one round or a report.
	Routines RoutinesView
	Round    RoundView
	Report   RoutineReportView
	Workload WorkloadView
	Results  ResultsView
	Week     WeekView
	// Fit is a published week's crew against the routines (#1429).
	Fit CrewFitView
	// Catalog is the view model for the catalog page.
	Catalog CatalogView

	// Orders is the view model for the orders list and add order form.
	Orders OrdersView
	// Invoices is the view model for the invoices page.
	Invoices InvoicesView
	// Executive is the view model for the executive report.
	Executive ExecutiveView
	// ProductReport is the view model for the products report.
	ProductReport ProductReportView
	// Ledger is the view model for the ledger page.
	Ledger LedgerView
	// Payroll is the view model for the payroll page.
	Payroll PayrollView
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
	// Unreviewed shifts in the period, and the week to review them (#428).
	Unreviewed int
	ReviewWeek string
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
	Form        LedgerForm
	SellsFood   bool                // offer "Food bought"
	AddFood     bool                // the form is for food: it opens with only the amount to fill in
	PayAccounts []FoodAccountOption // what food can be paid from, when that is posted (#1540)
	// FoodPostsWhen says which dates of food bought go into the books.
	FoodPostsWhen     string
	IncomeCategories  []string
	ExpenseCategories []string

	// Books is the close-the-books panel (#587), shown to the owner only.
	Books BooksLockView
}

// BooksLockView is the owner's "Close books through" panel.
type BooksLockView struct {
	Show          bool
	Closed        bool
	ClosedThrough string // YYYY-MM-DD
	ClosedLabel   string
	MaxDate       string // latest date the books can be closed through (today)
	History       []BooksLockRow
}

// BooksLockRow is one close or reopen.
type BooksLockRow struct {
	When, What, Reason string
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
	// RequestKey is the form's one-time key.
	RequestKey string
	// PaidFrom is the account food was paid from (#1540).
	PaidFrom string
}

// ExecutiveView is everything the executive report renders.
// MissingCostRow is one product on the executive report whose sales in the
// range have no recorded cost. URL is empty for lines with no catalog product.
type MissingCostRow struct {
	Name    string
	URL     string
	Lines   int64
	CostNow bool
}

// TaxOnBooksView is the report's tax section, as printed amounts. Other is
// "" when nothing else touched the tax accounts.
type TaxOnBooksView struct {
	Collected, Recoverable, Net, Other string
	// Claimable is set when more was paid on purchases than collected; Net
	// is then printed without its sign.
	Claimable bool
}

type ExecutiveView struct {
	Unavailable bool
	Error       string
	// AccountantExport offers the sales, tax and payments CSV downloads.
	AccountantExport bool
	// TaxByRate links to the tax at each rate, for a business with tax
	// categories (#1536).
	TaxByRate bool

	// Range: From / To as YYYY-MM-DD for the form, Label for display.
	From, To string
	Label    string
	Presets  []ReportPreset

	Orders   int
	Sales    float64
	SalesTax float64
	// TaxOnBooks is tax on sales beside tax claimed back on purchases, from
	// the ledger (#1538); nil for a business that claims none back.
	TaxOnBooks         *TaxOnBooksView
	GrossProfit        float64
	GrossProfitKnown   bool
	EstimatedFoodCost  float64
	UncountedCost      float64
	FoodBought         float64
	FoodInBooks        float64
	BooksGap           string // what the books are missing about food
	Food               bool   // show the two side by side
	MissingSalesCosts  int64
	MissingReturnCosts int64
	// MissingCost names the products whose sales lack a cost, when gross
	// profit is unavailable (#1294).
	MissingCost     []MissingCostRow
	MissingCostMore bool
	HasNegativeDays bool
	Invoiced        float64
	Collected       float64
	Outstanding     float64
	Overdue         float64
	OverdueCount    int

	Days []DayBar
	// AxisStart / AxisEnd label the chart's first and last day.
	AxisStart, AxisEnd string

	TopProducts  []RankRow
	TopCustomers []RankRow
	LowStock     []LowStockRow
	NotCounted   int // active products not counted yet, so not judged

	// Targets are the owner's targets against their actuals (#465).
	Targets []TargetRow

	StaffHours  string // e.g. "312.5"
	ActiveStaff int

	// Waste is stock taken out as damaged, expired or lost in the range,
	// at its cost when taken out (#1117). WasteShown is false when the
	// figure could not be read.
	WasteShown   bool
	Waste        []WasteRow
	WasteUnits   int
	WasteCost    float64 // known lines only
	WasteUnknown int     // products whose cost is unavailable
}

// WasteRow is one product's damaged, expired or lost stock.
type WasteRow struct {
	Name, SKU, Unit string
	Units           int
	Cost            float64
	CostKnown       bool
	Reason          string
}

// ReportPreset is a quick date-range link, e.g. "Last month".
type ReportPreset struct {
	Label  string
	URL    string
	Active bool
}

// ProductReportView is everything the products report renders (#1653).
type ProductReportView struct {
	Unavailable bool
	Error       string
	From, To    string // yyyy-mm-dd
	Label       string // e.g. "Dec 1, 2026 – Dec 6, 2026"
	Sort        string
	Channel     string // "" for counter and online together
	Presets     []ReportPreset
	Sorts       []ReportPreset
	Channels    []ReportPreset
	CSVURL      string

	Rows             []ProductReportRow // this page only
	Total            ProductReportRow   // the whole range
	Count            int                // rows in the whole range
	Products         int                // products among them
	Page, Pages      int
	PrevURL, NextURL string

	MissingProducts int
	MissingUnlisted bool // sales with no products listed have no cost
	MissingSales    int
	MissingAmount   float64
}

// ProductReportRow is one product, or the totals. Cost, Profit and Margin
// mean nothing unless CostKnown (and HasMargin).
type ProductReportRow struct {
	Name, SKU, URL string
	Units          int
	Sales          float64
	Cost           float64
	Profit         float64
	Margin         string
	CostKnown      bool
	HasMargin      bool
	// MadeToOrder: the cost is the owner's estimate for a dish (#1158), so
	// the profit and margin are incomplete. On the total, some row's is.
	MadeToOrder bool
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
	// Business is the workspace name printed on invoices.
	Business string
	// Outstanding is the total of unpaid invoices; Overdue of those past due.
	Outstanding float64
	Overdue     float64
	// Counts by status, for the list's filters. Unpaid includes overdue.
	Unpaid, OverdueCount, Paid, Void int

	// Methods and Today fill the record-payment form.
	Methods []PaymentMethodOption
	Today   string // YYYY-MM-DD
	// PaymentKey is the record-payment form's one-time key.
	PaymentKey string

	// MailOn is set when invoices can be emailed from this server;
	// AutoReminders when this business has automatic overdue reminders on.
	MailOn        bool
	AutoReminders bool
	// CanManage: owners and admins, who can change the reminder setting.
	CanManage bool
}

// PaymentMethodOption is a choice in the payment method list.
type PaymentMethodOption struct {
	Key      string
	Label    string
	RefLabel string // what the reference field means for this method
}

// InvoicePaymentRow is one payment received against an invoice.
type InvoicePaymentRow struct {
	ID        int
	Date      string
	Amount    float64
	Method    string
	Reference string
	Note      string
	By        string
}

// InvoiceRow is one invoice in the list and detail panel.
type InvoiceRow struct {
	ID        int
	Code      string // e.g. "INV-0007"
	OrderID   int
	OrderCode string
	Customer  string
	// BillTo is the customer's company, address and contact lines.
	BillTo []string
	// SellerNumber is the seller's tax registration number and its label,
	// both "" when none is printed.
	SellerNumber, SellerNumberLabel string
	IssueDate                       string
	DueDate                         string
	// IssueISO and DueISO fill the change dates form ("2026-10-29").
	IssueISO, DueISO, OrderDate string
	PaidOn                      string
	Amount                      float64
	// Status is unpaid, overdue, paid or void.
	Status      string
	StatusLabel string // "Unpaid", "Overdue", "Paid", "Void"
	// Selected opens this invoice's card (?id=ID).
	Selected bool
	// Open invoices can be marked paid or voided.
	Open  bool
	Items []OrderItemRow
	Notes string
	// Money breakdown from the order (see OrderRow).
	Subtotal      float64
	ItemDiscounts float64
	Discount      float64
	TaxRemoved    float64 // tax taken out of the price of a sale with no tax
	TaxRate       float64
	Tax           float64
	TaxName       string // "Sales tax", "VAT"
	TaxInclusive  bool   // Tax is inside Total, not added to it
	// TaxAdded is printed above the total and TaxNotes below it, rate by
	// rate when products have tax categories (domain.TaxLines).
	TaxAdded, TaxNotes []domain.TaxLine
	Breakdown          bool

	// CustomerEmail is where "Email invoice" sends it ("" if none);
	// LastEmailed describes the newest send, e.g. "Reminder emailed Dec 8".
	CustomerEmail string
	LastEmailed   string
	// CanRemind: unpaid with a balance, so a payment reminder makes sense.
	CanRemind bool

	// Payments received, what they add up to, and what's still owed.
	Payments   []InvoicePaymentRow
	AmountPaid float64
	Balance    float64
	PartlyPaid bool
	// Voidable is set for open invoices with no payments.
	Voidable bool
}

// DashboardView is everything the dashboard renders.
type DashboardDecision struct {
	ID, Title, URL, Summary, Status, Reason, Date string
	ActorID                                       int
}

type LifecycleStage struct {
	Key, Label, Action, Href string
}

type DashboardLifecycle struct {
	Stage    LifecycleStage
	Options  []LifecycleStage
	Manual   bool
	Planning bool
}

// DashboardStore summarizes the online store launch checklist.
type DashboardStore struct {
	Done, Total, Warnings int
	Live, Ready           bool
	Next, NextHint        string
}

type DashboardView struct {
	// Currency is the business's currency code; amounts are written in it
	// (#1334). Empty means US dollars.
	Currency string
	// BusinessSetUp is set when the workspace has its time zone (#940).
	BusinessSetUp bool
	Lifecycle     *DashboardLifecycle
	// Store is the online store's launch readiness, for owners and admins
	// whose business has a store.
	Store            *DashboardStore
	DecisionFailed   bool
	PendingDecisions []DashboardDecision
	DecisionHistory  []DashboardDecision

	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// CanManage is set for owners and admins: they see sales and money.
	CanManage            bool
	PickupAlertWorkspace int
	// Assistant shows Aum, the command bar (#570, #604).
	Assistant bool

	Greeting string // "Good morning"
	Date     string // "Tuesday, December 8"

	// Money (owners and admins). MoneyFailed hides it with a short note.
	CollectedToday  string
	CollectedMonth  string
	GrossProfit     string
	ProfitNote      string
	MoneyFailed     bool
	SalesToday      string
	OrdersToday     int
	TodayTrend      Trend
	Week            []DashboardBar // the last 7 days, ending today
	WeekTotal       string
	WeekHasNegative bool
	SalesMonth      string
	OrdersMonth     int
	MonthTrend      Trend
	Owed            string
	Overdue         string // "" when nothing is past due
	RecentOrders    []DashboardOrder

	// BestDay: today's net sales are the best of the last 7 days (a win).
	BestDay bool

	// Attention lists what needs someone today; empty means all caught up.
	Attention []AttentionItem

	OnClock      []DashboardOnClock
	OnClockCount int
	ClockFailed  bool

	OpenTasks      int
	OverdueTasks   int
	ActiveStaff    int
	Members        int
	PendingInvites int

	// Setup is the getting-started checklist; hidden once every step is done.
	Setup        []SetupStep
	SetupDone    int
	SetupPercent int

	// FirstRun is the 3-step guide to a first staff scorecard (#50):
	// shown to owners and admins until every step is done or it is hidden.
	FirstRun        []SetupStep
	FirstRunDone    int
	FirstRunPercent int
	ShowFirstRun    bool

	// FirstSale is the one prominent action for a workspace with no orders
	// yet (#398). It sends a product-less workspace through the product form
	// and back to the sale.
	FirstSaleShow                 bool
	MenuImport                    bool // Aum can read a menu into the first products (#1103)
	FirstSaleHref, FirstSaleLabel string
	FirstSaleHint                 string

	// Tour is the "first sale in five minutes" rehearsal (#1177); nil when
	// it should not show.
	Tour *FirstSaleTourView
}

// FirstSaleTourView is one owner's place in the first-sale tour. State is
// "active", "skipped" or "done". Next is the index of the step to do now.
type FirstSaleTourView struct {
	State   string
	Active  bool
	Steps   []SetupStep
	Next    int
	Done    int
	Percent int
	// Menu is set for restaurants: steps and notes use menu words (#1296).
	Menu bool

	SkipPath, ResumePath, PracticePath, ReportPath string
}

// MailApp is a webmail link: "Open Gmail".
type MailApp struct{ Label, URL string }

// Trend compares a number with an earlier one: "▲ 12% vs last Tuesday".
type Trend struct {
	Text string
	Up   bool
	Down bool
}

// DashboardBar is one day of the sales chart.
type DashboardBar struct {
	Label    string // "Mon"
	Amount   string // "$120.00"
	Percent  int    // height relative to the largest absolute amount
	Negative bool
	Today    bool
}

// AttentionItem is one thing that needs doing, linking to where it's done.
type AttentionItem struct {
	Icon   string // icon name, see the "icon" template helper
	Tone   string // "red", "orange" or "blue"
	Title  string // "3 invoices overdue"
	Detail string // "$1,240.00 past due"
	Href   string
}

// DashboardOnClock is someone clocked in right now.
type DashboardOnClock struct {
	Name     string
	Initials string
	Role     string
	Since    string // "9:02 AM"
	For      string // "3h 12m"
	Long     bool   // open for 12 hours or more
}

// DashboardOrder is one recent order.
type DashboardOrder struct {
	ID          int
	Number      string // "ORD-0012"
	Customer    string
	Date        string // "Today", "Yesterday" or "Dec 3"
	Total       string
	Status      string // open, fulfilled, cancelled
	StatusLabel string
}

// SetupStep is one getting-started task. Hint, if set, says how to do it.
type SetupStep struct {
	Label string
	Href  string
	Done  bool
	Hint  string
}

// BillingView is everything the billing page renders.
type BillingView struct {
	Notice string
	Error  string

	// AIUsage is this month's AI spending and cap (#905), for owners and
	// admins; nil when not shown.
	AIUsage *AIUsageView

	// Enabled is false until Stripe is configured on the server.
	Enabled bool
	// CanManage is set for owners and admins.
	CanManage bool

	StatusLabel   string // "Free trial", "Active", "Payment failed", "Ended"
	TrialDaysLeft int
	TrialEndsOn   string // e.g. "Dec 21, 2026"
	// OnFree is set when the workspace pays for nothing and is on Free
	// (#730). IntroDaysLeft and IntroEndsOn are set as well while its
	// complimentary first month of Intelligent runs.
	OnFree        bool
	IntroDaysLeft int
	IntroEndsOn   string // e.g. "Jan 14, 2027"
	// IntelligentPrice is Intelligent's catalog price, e.g. "$69/month".
	IntelligentPrice     string
	Paid                 bool // active or past due: manage in the portal
	PlanEnded            bool
	PaymentDue           bool
	HasPortal            bool // a Stripe customer exists
	CardSubscriptionOpen bool

	// Plans to choose from.
	Plans []BillingPlan
	// The current paid plan (empty on a trial or after it ended).
	CurrentPlan  string // "Specialist"
	Locations    int
	CurrentTotal string // "$1,000.00/week"
	PayInPerson  bool
	PaidThrough  string // "Jan 6, 2027", in-person plans
	Quote        *BillingQuote
	// Pending is the open "pay in person" order, if any.
	Pending *BillingOrder
	// Order form values and problems after a failed submit.
	OrderForm   BillingOrderForm
	OrderErrors map[string]string
	// IsAdmin is set for AumKeeper staff (link to the orders page).
	IsAdmin bool
	// LaunchOffer is set while this workspace can claim the launch offer.
	LaunchOffer *BillingLaunchOffer
}

// BillingLaunchOffer is the launch offer as the billing page shows it.
type BillingLaunchOffer struct {
	Fee        string // the start fee if ordered now: "$69" or "$169"
	Regular    string // the start fee after the sign-up price ends: "$169"
	Months     int    // 12
	Monthly    string // the price after the first year: "$69"
	SignupEnds string // "Dec 17" while the sign-up price applies, else ""
}

// BillingPlan is one plan card on the billing page.
type BillingPlan struct {
	Key         string
	Name        string
	Price       string
	Interval    string
	PerLocation bool
	Summary     string
	Includes    []string
	CardEnabled bool
	Current     bool
	// ComingSoon plans are shown without a price and can't be ordered.
	ComingSoon bool
}

// BillingQuote shows the recurring total before redirecting to Stripe.
type BillingQuote struct {
	Plan         string
	Name         string
	Total        string
	Locations    int
	PerLocation  bool
	Confirmation string
}

// BillingOrder is an in-person order.
type BillingOrder struct {
	ID          int
	Business    string
	Plan        string
	Locations   int
	Total       string
	Interval    string
	Contact     string
	Phone       string
	Notes       string
	PlacedBy    string
	Placed      string
	Status      string
	PeriodsPaid int
	Activated   string
	ActivatedBy string
	// LaunchOffer: a one-time start fee (Total) for LaunchMonths.
	LaunchOffer  bool
	LaunchMonths int

	// Manual payments (#938). Due is empty until the first payment sets
	// the number of periods (PeriodsDue); Key makes the forms idempotent.
	PeriodsDue   int
	DueCents     int
	PaidCents    int
	Due          string
	Paid         string
	Balance      string
	BalanceInput string // balance as "34.50", to prefill the amount
	Key          string
	RefundKey    string
	RefundHint   string // what a full refund of an active order does
	Payments     []BillingPayment
}

// BillingPayment is one recorded payment or refund of a plan order.
type BillingPayment struct {
	When      string
	Refund    bool
	Amount    string
	Method    string
	Reference string
	By        string
}

// BillingOrderForm keeps the order form's values.
type BillingOrderForm struct {
	Plan         string
	Locations    string
	ContactName  string
	ContactPhone string
	Notes        string
}

// BillingAdminView is AumKeeper staff's list of in-person orders.
type BillingAdminView struct {
	Notice string
	Error  string
	Orders []BillingOrder
	// Payments: staff record payments and refunds per order (#938).
	Payments bool
	// LedgerDown: recorded payments can't be read, so no order can be
	// paid, refunded or activated from the page.
	LedgerDown bool
}

// PricingNoticeView is AumKeeper staff's pricing notice page (#145): the
// notice status, readiness yes/no answers, the activation preview counts and
// the businesses a notice can be sent to. It never carries a configured
// address, only whether one is set.
type PricingNoticeView struct {
	Notice string
	Error  string

	EarlyAccess bool
	NoticeDays  int
	// MayEndOn is the day early access may end on or after, "" when no
	// notice has been sent.
	MayEndOn string

	SalesAddressSet      bool
	AdminAddresses       int
	MailConfigured       bool
	CardCheckoutOff      bool
	SpecialistComingSoon bool

	PreviewLoaded                                                   bool
	TotalBusinesses, OnPaidPlan, InPersonPastGrace, InComplimentary int
	OnFree, TrialEndingEmails, TrialEndedEmails                     int
	OrdersWaiting, OrdersActivated                                  int

	Businesses []PricingNoticeRow
}

// CleanSlateView is AumKeeper staff's Operation Clean Slate page (#1048,
// #1116): the read-only inventory, and the dry run for one business with
// its removal form. Counts only; no customer, staff or financial detail.
type CleanSlateView struct {
	Notice string
	Error  string

	// RemovalEnabled is false until the founder's approved list is set.
	RemovalEnabled bool
	ApprovedCount  int

	Users, Businesses, ExtraLocations, Storefronts, StorefrontsPublished int

	Rows []CleanSlateRow

	// Preview is set on the dry-run page for one business.
	Preview *CleanSlateRow
}

// CleanSlateRow is one business with its counts.
type CleanSlateRow struct {
	ID        int
	Name      string
	Created   string
	Class     string
	Unclaimed bool

	Members, StoreStaff, Locations, Products, Customers, Orders, OnlineOrders int
	Invoices, InvoicePayments, PlanOrders, PlanOrdersActivated                int
	InvoicePaymentsTotal, Plan                                                string
	CardSubscription                                                          bool
	Journals, JournalsPosted, PayrollRuns, PayrollRunsPaid, TimeEntries       int
	Storefront                                                                string
	StorefrontPublished, Approved, PricingNoticeSent                          bool
	ServiceInquiries, CustomDomains                                           int

	// ReviewCode and Tables are set on the dry run.
	ReviewCode string
	Tables     []CleanSlateTable

	// Blockers are every reason it can't be removed now; none means the
	// removal form is shown.
	Blockers []string
}

// CleanSlateTable is how many rows one table would lose.
type CleanSlateTable struct {
	Name string
	Rows int
}

// PricingNoticeRow is one business on the pricing notice page.
type PricingNoticeRow struct {
	ID        int
	Name      string
	Created   string
	Creator   string
	Unclaimed bool
	// Sent reads "Notice sent Dec 18, 2026; pricing starts Jan 1, 2027"
	// once the notice went out.
	Sent string
	// CanSelect is true when a notice can still be sent to this business.
	CanSelect bool
}

// OrdersView is everything the orders list and add order pages render.
type OrdersView struct {
	// CanImport shows "Add several" to owners and admins.
	CanImport bool
	// RepeatNotes explain a sale filled from an earlier order.
	RepeatNotes     []string
	Rows            []OrderRow
	PickupOnly      bool
	CanManagePickup bool
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID is the order shown in the detail panel.
	SelectedID int
	// Notice / Error are one-line messages from the last action.
	Notice string
	Error  string
	// Counts by status, for the list's filters.
	Open, Fulfilled, Cancelled int
	// Older is where the next page of older orders starts (?before=), or 0
	// for none. OlderPage is set on every page but the newest.
	Older     int
	OlderPage bool

	// Add order form.
	Form      OrderForm
	Customers []OrderOption
	Products  []OrderOption
	// Categories are the products' categories, for the add order filters.
	Categories         []string
	NewProductID       int
	ProductImageFailed bool
	// Paged is set for a large catalog: Products is only its first page and
	// the page asks /addorder/products for the rest (#1391). ProductsFound
	// is how many match and ProductsNext where the next page starts (0: no
	// more). LineProducts are the products on the form's lines, by id, on
	// that page or not.
	Paged                       bool
	ProductsFound, ProductsNext int
	LineProducts                map[int]*OrderOption

	// Point of sale. TaxRate is the workspace's sales tax rate in percent.
	// CanDiscount is set for owners and admins: they may give discounts
	// and remove tax. CanSetTax is set for those who may change the tax
	// rate and the other financial settings (#1535). Cashier names who is selling.
	TaxRate     float64
	CanDiscount bool
	CanSetTax   bool
	Cashier     string
	// AskTax puts the tax question on the payment screen: nobody has said
	// what the business charges, and this person may (#1618).
	AskTax bool
	// TaxInclusive means the prices already include the tax.
	TaxInclusive bool
	// NoTaxReduces means a sale with no tax loses the tax inside its price.
	NoTaxReduces bool
	// ExampleRate is the rate shown as an example, never one that is set.
	ExampleRate string
	// Today is the business's calendar day (YYYY-MM-DD) in its own time
	// zone, so the sale screen doesn't treat today as another date when
	// the device's clock is in a different zone.
	Today string
	// Methods are the ways a sale can be paid, most common first.
	Methods []PaymentMethodOption

	// Receipt is the sale shown on /orders/{id}/receipt.
	Receipt OrderReceipt
}

// ReceiptWarning says how the sale just sent differs from the one recorded,
// and what to do about it: a title, a sentence or two at a time, and a link to
// where it is done when that isn't the receipt itself.
type ReceiptWarning struct {
	Title      string
	Text       []string
	Href, Link string
}

// OrderReceipt is a placed order shown as a receipt.
type OrderReceipt struct {
	// JustSold: this receipt is the landing page of a counter sale that was
	// committed and fully paid moments ago, not a repeat submit, a reversal
	// or a later visit. The page rings the sale sound once for it (#1192 WP05).
	JustSold bool
	Order    OrderRow
	Business string
	// SellerTax is the business's registration number as issued on the
	// invoice, when it had one.
	SellerTax currency.Tax
	Placed    string // e.g. "Dec 8, 2026, 1:42 PM"
	Paid      float64
	// PaymentState is "paid", "partial" or "unpaid" (#401). The receipt
	// never says a sale is complete or collected unless it is paid.
	PaymentState string
	// FirstSale is set on the receipt of the workspace's first order, which
	// closes the first-sale path from the dashboard (#398).
	FirstSale bool
	Balance   float64 // still owed; zero once paid
	Change    float64 // cash handed back, from the cash payment's note
	Payments  []InvoicePaymentRow
	// PDFURL is the invoice PDF, when there is an invoice.
	PDFURL string
	// Again is set when the same sale was sent twice: it was charged once.
	Again bool
	// Warn is set with Again when what was sent again is not what was
	// recorded, for example because another tab recorded the sale first.
	Warn *ReceiptWarning
	// Differs is the ?again= that Warn is about, "" without one.
	Differs       string
	ReturnToken   string
	CanVoid       bool
	ReturnItems   []ReceiptReturnItem
	Quote         *domain.SaleReversal
	QuotePayments []InvoicePaymentRow
	// QuoteLines lists the items in a return under review, and QuoteTotal
	// is the refund including tax, before anything is recorded (#447).
	QuoteLines       []ReturnLine
	QuoteTotal       float64
	Reversals        []ReceiptReversal
	ReversalRecorded bool
	ReversalError    string
}

type ReceiptReturnItem struct {
	MadeToOrder bool // nothing goes back to stock
	ID          int
	Name        string
	Sold        int // quantity sold on the original sale
	Returned    int // already returned in earlier reversals
	Available   int // still returnable
}

// ReturnLine is one item in a return being reviewed, before it is recorded.
type ReturnLine struct {
	Name     string
	Quantity int
	Restock  bool
	// Href links a recorded line to the product, whose stock history
	// shows the return; empty while a return is only under review.
	Href string
}

// ReceiptReversal is a recorded refund or void on a receipt, with the
// items it returned and whether each went back to stock (#447).
type ReceiptReversal struct {
	Date   string
	Method string
	Amount float64
	Note   string
	Lines  []ReturnLine
}

// OrderRow is one order in the list and detail panel.
type OrderRow struct {
	ID          int
	Code        string // e.g. "ORD-0042"
	Customer    string
	Date        string // e.g. "Dec 6, 2026"
	Status      string
	StatusLabel string // "Open", "Fulfilled", "Cancelled"
	// Online is set for orders placed through the online store.
	Online bool
	// Service is "dine_in", "takeaway" or ""; ServiceLabel is it in words
	// ("" when not stated).
	Service      string
	ServiceLabel string
	// Selected opens this order's card (?id=ID).
	Selected  bool
	Total     float64
	ItemCount int
	Items     []OrderItemRow
	Notes     string
	// Money breakdown: Subtotal is after item discounts; Discount is off
	// the whole order; Tax at TaxRate percent. Breakdown is set when any of
	// ItemDiscounts, Discount or Tax is not zero.
	Subtotal      float64
	ItemDiscounts float64
	Discount      float64
	TaxRemoved    float64 // tax taken out of the price of a sale with no tax
	TaxRate       float64
	Tax           float64
	TaxName       string // "Sales tax", "VAT"
	TaxInclusive  bool   // Tax is inside Total, not added to it
	// TaxAdded is printed above the total and TaxNotes below it, rate by
	// rate when products have tax categories (domain.TaxLines).
	TaxAdded, TaxNotes []domain.TaxLine
	Breakdown          bool
	// Open orders can be marked fulfilled or cancelled.
	Open bool
	// InvoiceID / InvoiceCode are set when the order has an invoice;
	// InvoiceVoid when that invoice was voided.
	InvoiceID   int
	InvoiceCode string
	InvoiceVoid bool
}

// OrderItemRow is one product line of an order.
type OrderItemRow struct {
	ProductID int
	SKU       string
	Name      string
	Quantity  int
	UnitPrice float64
	Discount  float64
	LineTotal float64
	// Note says why the price applied: "Wholesale", "Price for 10+".
	Note string
}

// OrderForm holds the add order form's values.
type OrderForm struct {
	CustomerID int
	WalkIn     bool
	OrderDate  string // YYYY-MM-DD
	Notes      string
	Service    string // "", "dine_in" or "takeaway" (#1154)
	Lines      []OrderLine
	// OrderDiscount is as typed ("10%" or "5.00"); TaxExempt removes tax.
	OrderDiscount string
	TaxExempt     bool
	// Token is the form's one-time key against double submits.
	Token string
}

// OrderLine is one product row in the add order form.
type OrderLine struct {
	ProductID int
	PackID    int
	Quantity  string
	Discount  string // as typed: "10%" or "2.50"
}

// OrderOption is a customer or product choice in the add order form.
type OrderOption struct {
	ID    int
	Label string
	// Products only: price and stock, for the form's running total.
	Price float64
	Stock int
	// MadeToOrder products are sold without tracking stock (#1158); Stock
	// then holds a large limit and the page says "Made to order".
	MadeToOrder bool
	// Name and Sub show the choice: a product's name and SKU, or a
	// customer's name and company / email / phone. Search is the text the
	// search box matches; Category and Thumb are for products.
	Name     string
	Sub      string
	Search   string
	Category string
	Thumb    string
	// Products: Sell is how it can be sold, as JSON for the sale page
	// (packs, wholesale and quantity prices, barcodes); Packs names its
	// pack sizes. Customers: Level is their price level.
	Sell  string
	Packs string
	Level string
}

// ProductFormData holds the raw (string) values of the add product form so
// they can be shown again after a validation error.
type ProductFormData struct {
	Family, Variant, Manufacturer, PartNumber, Specifications string
	SKU                                                       string
	Name                                                      string
	Brand                                                     string
	Barcodes                                                  string // one per line
	WholesalePrice                                            string
	Description                                               string
	Category                                                  string
	Unit                                                      string
	Price                                                     string
	Cost                                                      string
	StockQuantity                                             string
	ReorderLevel                                              string
	MadeToOrder                                               bool
	Status                                                    string
	RequestKey                                                string // the add form's one-time key
	TaxCategory                                               string // a category's id, "0" for the standard rate
}

// ProductRow is the view model for one catalog entry.
type ProductRow struct {
	Family, Variant, Specifications string
	ID                              int
	SKU                             string
	Name                            string
	Brand                           string
	// Codes are the barcodes and pack SKUs that scan to it, for search.
	Codes string
	// Packs describes its pack sizes, e.g. "6-pack · Case of 24".
	Packs        string
	StatusLabel  string
	Description  string
	Category     string
	Unit         string
	Cost         float64
	ReorderLevel int
	// Margin is (price - cost) / price in percent; HasMargin is false when
	// there is no price or cost to compare.
	Margin    int
	HasMargin bool
	// Markup is the same profit as a percent of the cost. BelowCost is a
	// recorded cost above the price. Both are cost figures: show them only
	// to those who may see cost.
	Markup    int
	BelowCost bool
	// OutOfStock is set at zero stock (LowStock is set too when tracked).
	OutOfStock bool
	// MadeToOrder is set for a product sold without tracking stock (#1158).
	MadeToOrder bool
	SoldOut     bool // off sale for now
	// NotCounted is set when nobody has counted it yet: the stock is unknown.
	NotCounted bool
	// MinAge is the product's age restriction, 0 when none (#1166).
	MinAge int
	// StockPercent fills the stock meter: 100 at three times the reorder
	// level (or 100 when reordering is not tracked and stock remains).
	StockPercent  int
	Price         float64
	StockQuantity int
	Status        string
	LowStock      bool
	// ImageURL is the product's picture (empty when it has none);
	// ThumbURL is a small version of it for lists and cards.
	ImageURL string
	ThumbURL string
	// Initial is shown in place of a missing picture, e.g. "R".
	Initial string
}

// CustomersView is everything the customer list and add customer pages render.
type CustomersView struct {
	// CanImport shows "Add several" to owners and admins.
	CanImport bool
	Rows      []CustomerRow
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID is the customer shown in the detail panel.
	SelectedID int
	// Notice is a one-line message, e.g. after adding a customer.
	Notice string
	// Error is a one-line problem, e.g. a customer that no longer exists.
	Error string
	// Active and Inactive count the customers by status; Owing counts
	// active customers with unpaid invoices.
	Active, Inactive, Owing int
	// Form keeps the add or edit form's values after an error.
	Form CustomerForm
	// Editing is set on the edit form, for the customer EditID.
	Editing bool
	EditID  int
	// PhotoURL is the customer's photo on the edit form, if they have one.
	PhotoURL string
	// Action is where the form posts.
	Action string
	// CanDelete is set when the signed-in user may delete customers.
	CanDelete bool
	// HasOrders is set when the customer being edited has orders, so
	// deleting is refused.
	HasOrders bool
	// States lists the choices for the state field.
	States []string
	// Local is how addresses and phone numbers read in the business's
	// country (#1341).
	Local currency.Local
}

// CustomerRow is one customer in the list and detail panel.
type CustomerRow struct {
	ID       int
	Name     string
	Initials string
	// PhoneURI and SMSURI are tel: and sms: links; empty when the phone
	// number has too few digits.
	PhoneURI template.URL
	SMSURI   template.URL
	// Selected opens this customer's card (?customer=ID).
	Selected bool
	Company  string
	Email    string
	Phone    string
	Address  string // multi-line, e.g. "1 Main St\nAustin, Texas 78701"
	Notes    string
	Status   string
	Since    string // e.g. "Dec 6, 2026"

	// Order history.
	Orders      int
	OpenOrders  int
	Sales       float64 // orders that were not cancelled
	Unpaid      float64 // unpaid invoices
	UnpaidCount int
	// NextInvoice* is the oldest unpaid invoice; ID is 0 when nothing is owed.
	NextInvoiceID      int
	NextInvoiceCode    string
	NextInvoiceBalance float64
	LastOrder          string // e.g. "Dec 6, 2026"; empty with no orders
	Recent             []CustomerOrderRow

	// Wholesale customers show their resale certificate status (Resale is
	// a domain.Resale* value; ResaleLabel says it in words).
	Wholesale   bool
	Resale      string
	ResaleLabel string
	// CanDocs: the viewer may open the customer's documents.
	CanDocs bool
	// CanStatement: the viewer may open the customer's account statement.
	CanStatement bool
	// Money is the latest payments, returns and refunds, newest first.
	// Shown only with CanStatement.
	Money []CustomerMoneyRow
}

// CustomerMoneyRow is one payment, return credit or refund on a customer's
// account.
type CustomerMoneyRow struct {
	Date   string // e.g. "Dec 6, 2026"
	Label  string // e.g. "Payment (cash) on INV-0003"
	Amount string // e.g. "$10.00"
	// In is money received; a refund or return credit is not.
	In bool
}

// CustomerOrderRow is one of a customer's latest orders.
type CustomerOrderRow struct {
	ID            int
	Code          string // e.g. "SO-0012"
	Date          string
	Status        string
	StatusLabel   string // e.g. "Fulfilled"
	Total         float64
	InvoiceID     int
	InvoiceCode   string
	InvoiceStatus string
	// InvoicePaid and InvoiceDue are set for a partly paid invoice.
	InvoicePaid, InvoiceDue float64
	// Returned is what was refunded or voided, tax included; Voided means
	// the whole sale was voided. Both link to the receipt.
	Returned float64
	Voided   bool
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
	Status      string
	// PriceLevel is retail or wholesale; CanSetLevel is set for owners and
	// admins, who choose it.
	PriceLevel  string
	CanSetLevel bool
	// Version is when the customer was last saved, as the form was opened,
	// so a stale save is refused (#1545). Empty when adding.
	Version string
	// Typed is what a refused stale save had that differs from the latest
	// version shown in the form.
	Typed []TypedValue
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
	// AccountantSees says what an accountant can open, on the form and on
	// their invitation.
	AccountantSees string

	// Accept page.
	Token         string
	WorkspaceName string
	InvitedEmail  string
	InvitedRole   string
	InvitedBy     string
}

type TeamMember struct {
	ID    int
	Name  string
	Email string
	Role  string
	You   bool

	CanRemove     bool
	CanChangeRole bool
}

type TeamInvite struct {
	ID        int
	Email     string
	Role      string
	InvitedBy string
	ExpiresOn string // e.g. "Dec 13"
}

// BusinessSettingsView is Business settings (/settings/business, #1535), its
// live example and the summary for an accountant.
type BusinessSettingsView struct {
	Notice, Problem string // what just happened; Problem when nothing was saved
	Business        string
	Facts           []Fact // the settings as saved, in words
	Findings        []domain.Finding
	Confirmed       string // "Dec 24, 2026, 9:15 AM by owner@example.com", "" if not
	Open            bool   // show the form unfolded

	// The form, as typed or as saved, and what the country suggests.
	Registration, Name, Number, Rate string
	Inclusive, NoTaxReduces          bool
	YearMonth, YearDay, Version      string
	Months                           []SettingChoice
	Usual                            currency.Tax
	Suggested, RateNote              string
	SuggestedMonth, SuggestedDay     int // 0 when it is the calendar year
	SuggestedYear, YearNote          string
	Country                          string

	// Examples are sales under the values in the form; ExampleError stands
	// in when they can't be read. Asking lists what a money change does
	// and is set when the page is asking the owner to confirm one.
	Examples     []ExampleRow
	ExamplePrice string
	ExampleTax   string // the tax column's heading
	ExampleError string
	Asking       []string
	AskingSales  bool // the change is to what sales charge

	// PurchaseTax is the choice for tax on purchases (#1538), and
	// PurchaseTaxNote what the country's profile says about it.
	PurchaseTax, PurchaseTaxNote string

	TimeZoneURL string // where the time zone is changed, "" if not by this person
	YearURL     string // the report for this financial year
	Owner       bool   // may choose who changes these settings
	ReadOnly    bool   // an accountant who may look but not change
	Admins      []SettingChoice
	History     []FinanceHistoryRow
	MadeOn      string // on the summary
}

// Fact is one setting in words.
type Fact struct{ Label, Value string }

// SettingChoice is an option; On is whether it is chosen.
type SettingChoice struct {
	Value, Label string
	On           bool
}

// ExampleRow is one example sale. Was is what the customer pays now, when
// that would change.
type ExampleRow struct{ Label, Pays, Was, Tax, Keep string }

// TaxCategoriesView is /settings/business/tax-categories (#1536).
type TaxCategoriesView struct {
	Notice, Problem string
	ReadOnly        bool   // an accountant the owner has not allowed to change it
	Standard        string // the standard rate, "13%", or "" when none is set
	Rows            []TaxCategoryRow
	Form            TaxCategoryForm // as typed, after a problem or while asking
	Asking          []string        // what a change does, to confirm first
}

// TaxCategoryRow is one category. Title is its saved name; the rest is as
// saved, or as typed when Open.
type TaxCategoryRow struct {
	ID                   int
	Title, Name, Kind    string
	Rate, Treatment, Was string
	Products             int
	Active, Open         bool
}

// TaxCategoryForm is a category as typed. Was is what the page showed.
type TaxCategoryForm struct {
	ID                    int
	Name, Kind, Rate, Was string
}

// TaxChoice is one way to tax a product. InPrice is the rate inside its
// price, 0 when tax is added on top.
type TaxChoice struct {
	ID       int
	Label    string
	Selected bool
	InPrice  float64
}

// TaxReportView is /executive/tax.
type TaxReportView struct {
	From, To, Error string
	Presets         []ReportPreset
	Rows            []TaxReportRow
	NetSales, Tax   float64
	// Ledger is what Sales tax payable gained; Other is the part that isn't
	// from sales. Balanced: the rates and Other explain it exactly.
	Ledger, Other float64
	Balanced      bool
	Unposted      int
	UnpostedTax   float64
}

// TaxReportRow is one rate, net of refunds; Returned is the tax given back.
type TaxReportRow struct {
	Label                           string
	Net, Tax, Returned, ReturnedNet float64
}

// FinanceHistoryRow is one change to the settings.
type FinanceHistoryRow struct{ At, Who, What, Old, New string }

// AccountBar identifies the signed-in user on app pages.
type AccountBar struct {
	// Store is set for a staff member signed in with their PIN on a store
	// device: pages show a store bar (name, Done) instead of the app menu.
	Store bool

	CanManageCash bool
	// CanFinance links to Business settings: an owner, an admin an owner
	// allowed (#1535), or an accountant.
	CanFinance bool
	// Accountant is set for a business's outside accountant (#1537): the
	// menu lists only what they can open, pages leave out what they can't
	// use, and Aum isn't there.
	Accountant bool
	// PlatformAdmin is set for AumKeeper staff (ADMIN_EMAILS): the menu
	// links to the staff pages. The pages check the address themselves.
	PlatformAdmin bool
	Email         string
	FirstName     string
	WorkspaceName string
	// Business is the workspace's id for the business binding (#841):
	// every POST form and script write on the page carries it. Empty
	// outside a business.
	Business string
	// Currency is the business's ISO currency code ("USD", "NPR"; #1334).
	// Pages print the business's amounts in it; empty means US dollars.
	Currency string
	// Tax is what the business calls its tax, and its registration number
	// (#1339).
	Tax currency.Tax
	// CostTaxHint says whether to type costs with or without tax (#1538);
	// "" while the business hasn't said how tax on purchases is treated.
	CostTaxHint string
	PurchaseTax string // the setting itself, a domain.PurchaseTax constant
	// PriceTaxRate is the tax rate inside the business's prices, in
	// percent; 0 when tax is added or none is charged. Pages that compare
	// a price with a cost take it off first.
	PriceTaxRate float64
	// Scope names this workspace and person ("w12u34"). Browser storage that
	// holds work in progress is keyed by it, so a shared device never shows
	// one account's draft to another (#547).
	Scope string

	// Plan state, for the dashboard banner.
	TrialDaysLeft int  // > 0 while on a free trial
	PlanEnded     bool // read-only: trial over or canceled
	PaymentDue    bool // a payment failed; still working for now
	// SaveBlocked is set when the user was sent here after trying to save
	// while PlanEnded.
	SaveBlocked bool
	// NoAum is set when the workspace's plan does not include Aum (Free
	// after its first month), so the page does not offer field drafting
	// (#761). The server refuses the request either way.
	NoAum bool
}

// AuthView is everything the sign-in and onboarding pages render.
// TwoFactorView is the two-factor sign-in pages (#468).
type TwoFactorView struct {
	Notice, Error string
	Enabled       bool
	CodesLeft     int
	// SetupKey and SetupURI are shown while a new authenticator waits for
	// its first code. SetupURI is an otpauth:// link the server built, so
	// it is marked safe for the link's href.
	SetupKey string
	SetupURI template.URL
	// RecoveryCodes are shown once, right after they are made.
	RecoveryCodes []string
	// Required is set when the business requires two-factor of this person.
	Required bool
	// IsOwner shows the business requirement setting; BusinessRequires is
	// its current value.
	IsOwner, BusinessRequires bool
	BusinessName              string
	// NoBusiness is a platform admin with no business of their own (#1118):
	// the page links back to the staff pages, not a dashboard.
	NoBusiness bool
	// TriesLeft is shown on the sign-in code page after a wrong code.
	TriesLeft int
}

type AuthView struct {
	// Notice / Error are one-line messages for the page.
	Notice string
	Error  string
	// Email is the address a sign-in link was sent to.
	Email string
	// Token is the sign-in link token on the confirm page.
	Token string
	// MailApp opens the user's webmail on the "check your email" page
	// (empty for addresses we don't recognize).
	MailApp MailApp
	// Resent is set after "send a new link" on the check-email page.
	Resent bool
	// UserEmail is the signed-in user's address.
	UserEmail string
	// PlatformAdmin is set on workspace setup for AumKeeper staff, who are
	// pointed to the staff pages instead (#889).
	PlatformAdmin bool

	Workspace WorkspaceForm
	// Choices for the workspace setup selects.
	Industries []string
	TeamSizes  []string
	States     []string
	TimeZones  []TimeZoneChoice
	// Countries is empty while only the default one is offered: then
	// nothing about countries is shown.
	Countries []CountryChoice
}

// CountryChoice is one country an owner can choose, at setup or on the
// Data page (#1341).
type CountryChoice struct {
	Code, Name string
	// Money is the currency that comes with it: "Nepalese rupee (Rs)".
	Money string
	// Zones holds the names a device there may give its time zone, the one
	// to save first, separated by spaces. Empty when it has several zones.
	Zones      string
	RegionName string
	Regions    []string
}

// TimeZoneChoice is one option of the setup form's time zone select.
type TimeZoneChoice struct {
	Value, Label string
}

// WorkspaceForm holds the workspace setup form's values.
type WorkspaceForm struct {
	FullName     string
	BusinessName string
	Industry     string
	TeamSize     string
	State        string
	SalesTaxRate string // optional, percent as typed; blank means not set yet
	TimeZone     string // optional IANA name; blank keeps the deployment default
	Country      string // ISO code; blank means the default country (#1341)
	// Quick is the one-question setup (#1204): only the business name is
	// asked, and the owner's name may stay blank.
	Quick bool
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
	// CanReview links owners and admins to Review hours (#428).
	CanReview bool
	Week      string // YYYY-MM-DD of the Monday shown
	Rows      []TimesheetRowView
	DayTotals [7]string
	Total     string
	Overtime  string
	AnyOpen   bool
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
	TimeZone string
	Staff    []TimeClockRow
	Recent   []TimeClockLog
	// Unavailable is set when there is no database or loading failed.
	Unavailable bool
	// SelectedID preselects a staff member (after a clock action).
	SelectedID int
	// CanClock: the viewer may clock people in and out (owners and
	// admins). Members clock themselves from My day.
	CanClock bool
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
	ID       int
	Name     string
	Initials string
	Role     string
	Status   string
	Code     string // employee code
	Email    string
	Phone    string
	PhoneURI template.URL // "tel:+15551234567"; "" when the number has no digits
	SMSURI   template.URL

	// OnClock is set while the person has an open shift.
	OnClock bool
	OnSince string // "9:02 AM"
	OnFor   string // "3h 12m"
	Long    bool   // open over 12 hours
	// Tasks are this person's unfinished and recently finished tasks.
	Tasks     []TaskRow
	OpenTasks int
	// Selected is the staff member whose tasks the page shows first.
	Selected bool
	// ToDo is what is still missing from an active person's record. It is
	// a reminder and blocks nothing.
	ToDo []StaffToDo
	// CanInvite offers an invitation to sign in, as a Member. Invited is
	// set while one is waiting. Both are for owners and admins only.
	CanInvite bool
	Invited   bool
}

// StaffToDo is one detail to add later, linked to its field.
type StaffToDo struct {
	Label string
	Href  string
}

// TasksView is everything the task list and add task pages render.
type TasksView struct {
	ProjectTools, ProjectsUnavailable bool
	Milestones                        []domain.TaskMilestone
	// ByProject shows Rows top down: Projects, then Loose (tasks outside
	// any project). Narrowed means a filter hides some tasks.
	ByProject, Narrowed bool
	Projects            []TaskProject
	Loose               []TaskRow
	// MilestoneChoices are the places a task can go, on the task form.
	MilestoneChoices []Option

	Unavailable       bool
	IssuesUnavailable bool
	Notice            string
	Error             string

	// Filter is "open", "done" or "all"; StaffFilter is a staff ID or 0.
	Filter      string
	StaffFilter int
	// Query is the search text (title or notes), or "".
	Query string
	Rows  []TaskRow
	// Attention counts open tasks that need someone now; Focus narrows
	// the open list to one of them ("overdue", "today", "check" or
	// "unassigned") and FocusLabel names it, like "overdue".
	Attention  TaskAttention
	Focus      string
	FocusLabel string
	// CanDelete is set for owners and admins. They can also cancel tasks
	// and rate finished ones.
	CanDelete bool
	// BulkMax is how many tasks one bulk action can change; Select all
	// stops there.
	BulkMax int

	// Add task form.
	Form       TaskForm
	Errors     map[string]string
	Staff      []Option
	Priorities []Option
	Repeats    []Option
	// Next is where the form returns after saving (a local path).
	Next string
}

// TaskProject is one project with its milestones, for the By project view.
type TaskProject struct {
	ID                  int
	Name                string
	Target, TargetLabel string // "2027-02-01", "Feb 1, 2027"
	Completed           int    // finished milestones
	// Rolled up from the milestones. OpenIssues counts the tasks listed.
	Done, Total, OpenIssues int
	Overdue                 bool
	Milestones              []TaskProjectMilestone
	// Hidden is set when a filter leaves nothing to show here.
	Hidden bool
}

// TaskProjectMilestone is one milestone with the tasks the page lists.
type TaskProjectMilestone struct {
	ID            int
	Name          string
	Due, DueLabel string
	Done, Total   int
	Overdue       bool
	OpenIssues    int
	Rows          []TaskRow
}

// TaskAttention counts the open tasks that need action now. ToCheck and
// Unassigned are only counted for owners and admins.
type TaskAttention struct {
	Overdue, DueToday, ToCheck, Unassigned int
	Day, Upcoming, Issues, Rework          int
}

// Any reports whether any task needs attention.
func (a TaskAttention) Any() bool {
	return a.Overdue+a.DueToday+a.ToCheck+a.Unassigned+a.Issues+a.Rework > 0
}

// TaskRow is one task in a list.
type TaskRow struct {
	Maintenance   bool
	Reported      string
	Milestone     string
	MilestoneID   int
	PickupOrderID int
	ID            int
	Title         string
	Notes         string
	StaffID       int
	StaffName     string // "" when unassigned
	Priority      string // "low" … "critical"
	PriorityLabel string
	Status        string // "todo", "in_progress", "done", "cancelled"
	StatusLabel   string // "Assigned", "In progress", "Done", "Cancelled"
	Due           string // "Due today", "Overdue · Dec 3", or ""
	Overdue       bool
	DueToday      bool
	// Training is set for training assigned under an improvement plan.
	Training bool
	// CancelReason says why a cancelled task was called off.
	CancelReason string
	// NeedsCheck: done goes to an owner or admin first; CheckNote says why
	// it was sent back (shown while it's being redone).
	NeedsCheck bool
	CheckNote  string
	// Media are photos, videos and links that show how to do the task;
	// CanAddMedia shows the "add" control.
	Media          []TaskMediaRow
	CanAddMedia    bool
	Issues         []domain.TaskIssue
	IssuesResolved int
	IssueProgress  int
	CanEditIssues  bool
	// RepeatLabel is like "Repeats weekly", or "" for a one-off task.
	RepeatLabel string
	// Comments are notes between the assignee and managers; CanComment
	// shows the form.
	Comments   []TaskCommentRow
	CanComment bool
	// CanWork: the viewer may start, finish, reopen and change issues
	// (owners and admins, or the person assigned).
	CanWork bool
}

// TaskCommentRow is one comment as shown on a task.
type TaskCommentRow struct {
	Author, Body, When string
}

// TaskMediaRow is one photo, video or link on a task. URL is the file's
// address for photos and videos, the link otherwise.
type TaskMediaRow struct {
	ID, TaskID int
	Kind       string
	Title      string
	URL        string
	CanDelete  bool
}

// TaskForm holds the add task form's values.
type TaskForm struct {
	Maintenance bool
	// EditID is the task being edited, or 0 on the add form.
	EditID   int
	Title    string
	Notes    string
	StaffID  string
	Priority string
	DueDate  string // YYYY-MM-DD
	// NeedsCheck: an owner or admin checks the work before it counts as done.
	NeedsCheck bool
	// Repeat is how often it comes back (domain.TaskRepeat*).
	Repeat string
	// MilestoneID is the milestone it belongs to, or "".
	MilestoneID string
}

type Renderer struct {
	Tmpl  *template.Template
	Debug bool
	// byCurrency holds a copy of Tmpl for each currency other than US
	// dollars, whose currency helpers print that currency (#1334). A page
	// for a business in one of them renders from its copy; every other page
	// renders from Tmpl, so US pages are unchanged.
	byCurrency map[string]*template.Template
}

// AddCurrency registers the template set used for a business whose amounts
// are in code. Call it while setting up, before serving.
func (r *Renderer) AddCurrency(code string, t *template.Template) {
	if r.byCurrency == nil {
		r.byCurrency = map[string]*template.Template{}
	}
	r.byCurrency[code] = t
}

// templatesFor is the template set for a business's currency.
func (r *Renderer) templatesFor(code string) *template.Template {
	if t, ok := r.byCurrency[code]; ok {
		return t
	}
	return r.Tmpl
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

	t := r.templatesFor(data.Account.Currency).Lookup(page)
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
	// Install once per complete document, including pages without app_nav.
	body := BindForms(buf.Bytes(), data.Account.Business)
	body = markCurrency(body, data.Account.Currency)
	if i := bytes.LastIndex(body, []byte("</body>")); i >= 0 {
		w.Write(body[:i])
		if b := data.Account.Business; b != "" {
			fmt.Fprintf(w, `<script src="/static/js/business-binding.js?v=1" data-business="%s"></script>`, template.HTMLEscapeString(b))
		}
		// Aum, the one assistant on every page (#604), except an
		// accountant's (#1537).
		if !data.Account.Accountant {
			mode, endpoint := aumSetup(data.Account)
			// data-scope keys the conversation Aum keeps in the tab (#904), as
			// drafts are keyed (#547): one person in one business. A store
			// device (staff PIN sessions) gets none, so Aum keeps nothing there.
			aumScope := data.Account.Scope
			if data.Account.Store {
				aumScope = ""
			}
			fmt.Fprintf(w, `<script defer src="/static/js/ask-aum.js?v=9c0e4039" data-mode="%s" data-ai="%t" data-endpoint="%s" data-scope="%s"></script>`,
				mode, aumDrafts(data.Account), endpoint, template.HTMLEscapeString(aumScope))
		}
		body = body[i:]
	}
	w.Write(body)
}

func (r *Renderer) OK(w http.ResponseWriter, page string, data *RenderData) {
	r.Render(w, page, data)
}

// PhotographView is one step of GET /products/photograph.
type PhotographView struct {
	ID            int // 0 when there is no product to show
	Name, Variant string
	Barcodes, SKU string
	Left          int    // products without a photo, this one included
	Filter        string // what the walk is narrowed to, "" for everything
	Upload        string // where the picture is posted
	Skip, Restart string
	Done          string
	Saved         bool
	Error         string
}

// ProductsSummary totals a workspace's catalog.
type ProductsSummary struct {
	NoPhoto, NoPrice, BelowCost int // active products (#1670)
	Total, Active, Inactive     int
	LowStock, OutOfStock        int
	// NoReorderLevel counts active products with no reorder level set;
	// they can run out without ever appearing in the restock list.
	NoReorderLevel int
	// Uncounted counts active products nobody has counted yet.
	Uncounted              int
	CostValue, RetailValue float64 // stock on hand at cost / at price
	Categories             []string
	// LowNames lists a few low-stock products for the alert.
	LowNames []string
}

// CatalogView is the catalog page: choose products, download or email.
type CatalogView struct {
	Unavailable bool
	Business    string
	Categories  []string
	// Counts of active products, in stock and in total, for the preview.
	InStock, Total int
	// Customers who can receive a catalog (active, with an email).
	Customers []CatalogCustomer
	// NoEmail counts active customers left out for having no email.
	NoEmail int
	Notice  string
	Error   string
	// Form keeps the chosen options and message.
	Category          string
	ShowStock         bool
	IncludeOutOfStock bool
	CustomerID        int
	Message           string
}

// CatalogCustomer is one choice in the "send to" list.
type CatalogCustomer struct {
	ID    int
	Label string // "Ann Lee (ann@example.com)"
}

// StaffSummary counts the staff page's segments.
type StaffSummary struct {
	Active    int
	Inactive  int
	OnClock   int
	OpenTasks int
	// ToDo is how many active people have details to add.
	ToDo int
	// CanClock: the viewer may clock staff in and out from this page.
	CanClock bool
}

// FeedbackAdminView is AumKeeper's own team's inbox of in-app feedback.
type FeedbackAdminView struct {
	Notice   string
	Error    string
	Status   string // current filter
	Filters  []FeedbackFilter
	Statuses []string
	Items    []FeedbackRow
}

// FeedbackFilter is one status tab with its count.
type FeedbackFilter struct {
	Key    string
	Label  string
	Count  int
	Active bool
}

// FeedbackRow is one piece of feedback.
type FeedbackRow struct {
	ID       int
	Kind     string // problem, idea, praise
	Message  string
	Page     string
	From     string
	Business string
	When     string
	Status   string
	IssueURL string
	Note     string
}

// ProductDetailView is everything the product page shows.
type ProductDetailView struct {
	// CanUseIngredients shows the ingredient list of a made-to-order product;
	// Ingredients is how many it has (#1529).
	CanUseIngredients bool
	Ingredients       int
	Locations         []domain.StockLocation
	LocationError     bool
	ID                int
	Name              string
	Initial           string
	ImageURL          string
	Status            string
	StatusTag         string // draft, active, …: for the badge
	// Form holds the details as saved (or as typed, after an error).
	Form ProductFormData
	// Version is the product's last change time, so a save can tell when
	// someone else saved in between.
	Version string
	// CanPrice is set for owners and admins: they change prices, cost,
	// status and pack sizes, and see cost and margin.
	CanPrice bool
	Statuses []Choice
	Unit     string
	// Taxes are the ways to tax it, nil for a business with no categories.
	Taxes []TaxChoice

	Price, Cost       float64
	WholesalePrice    float64
	HasWholesale      bool
	Margin, WMargin   int
	HasMargin, HasWMg bool
	TiersText         string
	Tiers             []TierRow

	Packs []PackRow

	Stock      int
	Reorder    int
	LowStock   bool
	OutOfStock bool
	// MadeToOrder products are sold without tracking stock (#1158).
	MadeToOrder bool
	SoldOut     bool // off sale for now
	NotCounted  bool // nobody has counted it yet; Stock is 0 but unknown
	Reasons     []Choice
	// ReceiptKey is the receive form's one-time key; ReceivePacks are the
	// pack sizes a delivery can be counted in. Receipt explains the
	// delivery just recorded.
	ReceiptKey   string
	ReceivePacks []ReceivePack
	Receipt      *ReceiptView
	Movements    []MovementRow
	Events       []EventRow

	Sales []SalesRow

	// Online is nil when the viewer can't manage the online store.
	Online *ProductOnlineView
	// Age is the product's age restriction (#1166); nil when the viewer
	// can't change it.
	Age *ProductAgeView
	// Prep is the product's usual preparation time (#1555); nil when the
	// viewer can't change it.
	Prep *ProductPrepView

	Notice string
	Error  string
	// Section names the part of the page an error belongs to.
	Section string
}

// ReceivePack is a pack size a delivery can be counted in.
type ReceivePack struct {
	ID    int
	Name  string
	Units int
}

// ReceiptView explains a delivery just received on the product page.
type ReceiptView struct {
	Again                   bool // the form was sent twice: nothing new was added
	Counted                 string
	Units                   int
	Unit                    string
	StockBefore, StockAfter int
	VendorRef               string
	ReorderLevel            int
	StillLow                bool
	HasCost                 bool
	UnitCost                float64
	CostBefore, CostAfter   float64
}

// ProductOnlineView is the product page's online store section.
// ProductAgeView is the age restriction section of a product page
// (#1166). MinAge is 0 when the product is unrestricted.
type ProductAgeView struct {
	MinAge  int
	Choices []Choice
}

type ProductOnlineView struct {
	// MinAge is set when the product is age-restricted: it can't be put
	// online (#1164), so the section says so instead of offering it.
	MinAge int
	// Look is what an unmarked product that isn't online looks like when it
	// may need an age limit ("alcohol"), so the section asks (#1594).
	Look              string
	AnyAge            bool // the owner just said customers of any age can buy it
	Published, Pickup bool
	Inquiry           bool   // customers can ask for a quote (#1192 WP06)
	Mode              string // how customers buy it: repository.SellOrder and so on (#1499)
	Price             string
	Slug              string // empty until the store is set up
	StoreEnabled      bool
	Active            bool // only active products show in the store
}

// Choice is a choice in a select, and whether it's the current one.
type Choice struct {
	Key, Label string
	Selected   bool
}

// TierRow is one quantity price.
type TierRow struct {
	MinQty int
	Price  float64
}

// PackRow is one pack size on the product page.
type PackRow struct {
	ID             int
	Name           string
	Units          int
	Price          float64
	WholesalePrice string // as typed; "" when same as retail
	HasWholesale   bool
	PerUnit        float64
	SKU            string
	Barcodes       string
	Active         bool
	TiersText      string
	Tiers          []TierRow
	InStock        int // whole packs the stock makes
	Margin         int
	HasMargin      bool
}

// MovementRow is one line of stock history.
type MovementRow struct {
	When      string
	Change    string // "+24", "−6"
	In        bool
	Balance   int
	Reason    string
	Note      string
	Who       string
	OrderID   int
	OrderCode string
}

// EventRow is one line of a product's change history.
type EventRow struct {
	When    string
	Summary string
	Who     string
}

// SalesRow is how a product sold over a period.
type SalesRow struct {
	Label     string // "Last 30 days"
	Units     int
	Orders    int
	Revenue   float64
	Profit    float64
	Margin    int
	HasProfit bool
	HasMargin bool
	// ProfitUnknown: a sold or returned line has no recorded cost.
	ProfitUnknown bool
}

// MyDayView is a team member's day: their clock, their tasks, and for
// owners and admins, work waiting to be checked.
type MyDayView struct {
	// Shifts are the person's next published shifts.
	Shifts      []ShiftChip
	Unavailable bool
	HasRecord   bool
	Name        string
	Role        string
	Date        string // "Tuesday, December 8"
	OnClock     bool
	Since       string // "9:02 AM"
	SinceISO    string
	Tasks       []TaskRow
	Overdue     int
	SentBack    int
	ToCheck     []TaskRow
	CanManage   bool
	Notice      string
	Error       string
	Next        string
	// Checklists are today's daily checklists, for anyone in the business.
	Checklists []ChecklistCard
	// Handoffs are unfinished checklist steps waiting for the next shift.
	Handoffs []HandoffCard
	// Rounds are routine rounds due now (#1405); Events is what a person
	// can report, shown only when the business has routines for it.
	Rounds      []RoundCard
	Events      []Option
	ReportToken string
	// ReportNew marks the next report as another one than the earlier ones.
	ReportNew bool
	// Emergencies are the events reported with one tap.
	Emergencies []Option
	// NextTask is the one task to do first: sent-back work, then the
	// first open task. Nil when nothing is assigned.
	NextTask *TaskRow
	// StaleSince is the day the person is still clocked in from, when
	// that is an earlier day ("Mon, Dec 8"); otherwise empty.
	StaleSince string
	// NoShiftToday is set when shifts are in use and none starts today.
	NoShiftToday bool
}

// HandoffCard is one unresolved handoff: the step, who passed it on, and why.
type HandoffCard struct {
	ID        int
	Checklist string
	Item      string
	Note      string
	By        string
	When      string // "Dec 12, 4:10 PM"
}

// ChecklistsView shows today's completion and lets managers edit the daily lists.
type ChecklistsView struct {
	Today                     []ChecklistCard
	StepsDone, StepsRemaining int
	Unavailable               bool
	Notice                    string
	Error                     string
	// ErrorID is the checklist the error belongs to (-1 for the new one).
	ErrorID  int
	Lists    []ChecklistEdit
	Starters []ChecklistEdit // offered when there are no lists yet
	New      ChecklistEdit   // the new-checklist form, refilled after an error
}

// ChecklistEdit is one checklist as an editable form: its items one per line.
type ChecklistEdit struct {
	ID    int
	Name  string
	Lines string
	Count int
}

// ChecklistCard is one checklist as ticked today.
type ChecklistCard struct {
	ID       int
	Name     string
	Done     int
	Total    int
	Percent  int
	Complete bool
	Items    []ChecklistLine
}

// ChecklistLine is one checklist item and who ticked it today.
type ChecklistLine struct {
	ID     int
	Title  string
	Done   bool
	DoneBy string
	DoneAt string // "8:52 AM"
}

// StoreView is the store login pages: the PIN pad, a staff member changing
// their PIN, and the owner's setup page.
type StoreView struct {
	Notice, Error string
	PINLength     int
	// Off: STORE_PIN_KEY is not set, so PINs can't be used.
	Off bool
	// NoDevice: this browser isn't set up as a store login.
	NoDevice             bool
	Business, DeviceName string
	// LockedSeconds is how long PIN entry stays paused after wrong tries.
	LockedSeconds int

	// Setup page.
	ThisDevice int
	Devices    []StoreDeviceRow
	Staff      []StoreStaffRow
}

// StoreDeviceRow is one store device on the setup page.
type StoreDeviceRow struct {
	ID                    int
	Name, Added, LastUsed string
	This                  bool
}

// StoreStaffRow is one active staff member and whether they have a PIN.
type StoreStaffRow struct {
	ID     int
	Name   string
	HasPIN bool
}

// CustomerDocsView is a customer's documents (resale certificates and
// others) for the business, or the upload page a customer opens from a
// request link.
type CustomerDocsView struct {
	Notice, Error string
	Errors        map[string]string
	CustomerID    int
	CustomerName  string
	Wholesale     bool
	Business      string

	// Resale is the resale certificate status (domain.Resale*); its
	// headline and detail are written for the banner.
	Resale, ResaleTitle, ResaleDetail string

	Docs     []CustomerDocRow
	Kinds    []Option // document kinds for the forms
	States   []string
	Requests []CustomerDocRequestRow
	// Checklist is each document kind's status, in form order.
	Checklist []CustomerDocStatusRow
	// NewLink is an upload link just created, shown once to copy.
	NewLink string
	// CanEmail: the customer has an email address and email is set up.
	CanEmail      bool
	CustomerEmail string

	// Upload page (customer side). Next says what happens after an upload.
	Next      string
	Token     string
	Asked     []CustomerDocAsk
	Message   string
	ExpiresOn string
	Done      bool
}

// CustomerDocRow is one document on the documents page.
type CustomerDocRow struct {
	ID                              int
	Kind, KindLabel, Title          string
	Number, State, Expires          string
	ExpiryState                     string // "", "expiring", "expired"
	FileName, Size, Added, FileType string
	FromCustomer, Verified          bool
}

// CustomerDocStatusRow is one line of the "What's needed" checklist.
type CustomerDocStatusRow struct {
	Label, Status, StatusLabel, Action string
}

// CustomerDocRequestRow is an open upload link.
type CustomerDocRequestRow struct {
	ID                    int
	Kinds                 string
	Expires, Sent, LastUp string
}

// CustomerDocAsk is one document a request link asks for.
type CustomerDocAsk struct {
	Kind, Label string
	IsResale    bool
	Received    int
}

// ScheduleView is one week of shifts.
type ScheduleView struct {
	Notice, Error string
	Errors        map[string]string
	CanEdit       bool
	Unavailable   bool

	WeekLabel                string // "Dec 14 – 20, 2026"
	Week, PrevWeek, NextWeek string // Monday dates, 2006-01-02
	IsThisWeek               bool
	Days                     [7]ScheduleDayHead
	Rows                     []ScheduleRowView
	Hours, Cost              string
	ShowCost                 bool
	Drafts, Shifts           int
	Staff                    []Option
	Form                     ShiftForm
	// OpenSheet shows the shift form on load (editing, an error, or a
	// tapped "+" for a person and day).
	OpenSheet bool
	// DayList is the same week by day, for phones.
	DayList []ScheduleDayList
	// Coverage warnings before publishing, for managers (#429). Blocking
	// counts the ones that must be fixed.
	Warnings []ScheduleWarningView
	// AskHours offers to save open hours, to a manager who has not.
	AskHours bool
	Blocking int
	// LastPublished confirms the week's latest publication, with the
	// warnings acknowledged then.
	LastPublished         string
	PublishedAcknowledged []string
	// UndoRepeat is the repeat the notice is about, when its shifts can
	// still be taken back (#1738).
	UndoRepeat int
	// Repeat is the form for repeating a day or a shift on other days.
	Repeat *ScheduleRepeatView
	// Letterhead heads the printed week and the PDF.
	Letterhead ScheduleLetterhead
	// RoutineFit says when a published week's crew can't do the routines
	// that are on (#1429).
	RoutineFit *RoutineFitNotice
}

// ScheduleRulesView is the open hours and rules form, as typed or as saved.
type ScheduleRulesView struct {
	Week, Error         string
	Days                [7]ScheduleRulesDay
	Rest, Daily, Notice string
}

// ScheduleRulesDay is one weekday of the form. From and To are "09:00".
type ScheduleRulesDay struct {
	Name             string
	Open             bool
	From, To, People string
}

// ScheduleLetterhead is the business on a printed schedule. Contact is its
// address and phone on one line, "" when neither is saved.
type ScheduleLetterhead struct {
	Name, Contact string
}

// ScheduleRepeatView is the "repeat on other days" form (#1738).
type ScheduleRepeatView struct {
	Title   string // "Repeat Monday, Dec 21"
	Day     string // the day repeated, 2026-12-21; empty for one shift
	ShiftID int    // the one shift repeated, or 0
	Summary string // "4 shifts, 33 hours"
	Shifts  []ShiftChip
	Days    []ScheduleRepeatDay
	Error   string
}

// ScheduleRepeatDay is a day the shifts can be repeated on.
type ScheduleRepeatDay struct {
	Date, Long string // "2026-12-22", "Tuesday, Dec 22"
	Weekend    bool
	Adds       int    // copies that would be added
	Hours      string // their hours, as a plain number for the running total
	Note       string // "Empty now", "2 shifts already; 1 left out"
	// Prev is the day before, when it is in the list too. With that day
	// also chosen this one gets AfterAdds copies and AfterHours hours.
	Prev       string
	AfterAdds  int
	AfterHours string
}

// ScheduleDayHead is a day column heading.
type ScheduleDayHead struct {
	Name, Num, Date string // "Mon", "14", "2026-12-14"
	Long            string // "Monday, Dec 14"
	IsToday         bool
	Hours           string
}

// ScheduleRowView is one person's week.
type ScheduleRowView struct {
	StaffID     int
	Name, Hours string
	Cost        string
	Overlap     bool
	Cells       [7][]ShiftChip
}

// ScheduleDayList is one day of the phone view.
type ScheduleDayList struct {
	Head   ScheduleDayHead
	Shifts []ShiftChip
}

// ShiftChip is one shift as shown.
type ShiftChip struct {
	ID, StaffID     int
	StaffName       string
	Time            string // "9am – 5:30pm"
	Start, End      string // "9am", "5:30pm"
	Day             string // "Fri, Dec 18" (My Day)
	Hours           string
	Position, Notes string
	Draft           bool
	Now             bool // happening now (My Day)
}

// ShiftForm is the add or edit shift form.
type ShiftForm struct {
	EditID           int
	StaffID          string
	Date, Start, End string
	Position, Notes  string
}

// ScheduleWarningView is one coverage warning on the schedule (#429).
type ScheduleWarningView struct {
	Key, Message string
	Blocking     bool
	EditURL      string // the shift to fix, for blocking warnings
	// Suggestion is one way out of it; SuggestionURL opens that shift.
	Suggestion, SuggestionURL string
}

// ShiftReviewView is a week of shifts for a manager to check before
// payroll prep (#428).
type ShiftReviewView struct {
	Unavailable bool
	Range       string // e.g. "Dec 7 – Dec 13, 2026"
	Week        string // YYYY-MM-DD of the Monday
	PrevWeek    string
	NextWeek    string
	Timezone    string
	Notice      string
	Error       string
	Rows        []ShiftRowView
	NeedsReview int // shifts with a problem or not yet reviewed
}

// ShiftRowView is one shift on the review page.
type ShiftRowView struct {
	ID       int
	Version  int
	Name     string
	In, Out  string // e.g. "Mon Dec 7, 9:00 AM"; Out is "" while open
	Hours    string // e.g. "7.50"
	Open     bool
	Reviewed bool
	Issues   []string
}

// ShiftEditView is the form to correct a shift or add a missed one.
type ShiftEditView struct {
	New      bool // adding a missed shift
	ID       int
	Version  int
	Name     string
	Week     string // YYYY-MM-DD, for the way back to the review page
	Timezone string
	Open     bool
	Reviewed bool
	// Form values: datetime-local "2006-01-02T15:04" in the business zone.
	StaffID  int
	In, Out  string
	Reason   string
	Error    string
	Staff    []ShiftStaffOption
	Changes  []ShiftChangeView
	Original string // the employee's own punches, when corrected
}

// ShiftStaffOption is a person a missed shift can be added for.
type ShiftStaffOption struct {
	ID   int
	Name string
}

// ShiftChangeView is one line of a shift's history.
type ShiftChangeView struct {
	What   string // e.g. "Corrected: 9:00 AM – 5:00 PM → 9:00 AM – 5:30 PM"
	Reason string
	Who    string
	When   string
}

// AumDrafting reports whether Aum may draft field values with AI: a Claude
// API key is set and AUM_GUIDE is not "off".
func AumDrafting() bool {
	return strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" && os.Getenv("AUM_GUIDE") != "off"
}

// aumDrafts reports whether this page may ask Aum to draft a field with AI.
// POST /assistant/guide needs a signed-in workspace (#761), so public pages
// and store logins never offer it, and neither does a workspace whose plan
// leaves Aum out (NoAum). The plan is checked on the server for every
// request; the script also stops offering drafts once it is refused.
func aumDrafts(acct AccountBar) bool {
	return AumDrafting() && acct.Email != "" && acct.WorkspaceName != "" && !acct.Store && !acct.NoAum
}

// aumSetup picks Aum's mode and where its general questions go: the command
// router in a workspace, the website helper on public pages, or nowhere
// (local help) when AI is off or for store logins.
func aumSetup(acct AccountBar) (mode, endpoint string) {
	key := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != ""
	if acct.Email != "" && !acct.Store && acct.WorkspaceName != "" {
		if key {
			return "workspace", "/assistant/command"
		}
		return "workspace", ""
	}
	if acct.Store {
		return "workspace", ""
	}
	if key && os.Getenv("PUBLIC_ASSISTANT") != "off" {
		return "public", "/assistant/ask"
	}
	return "public", ""
}

// AIUsageView is the AI spending card on the billing page (#905).
type AIUsageView struct {
	Spent, Cap, PlanCap string // "$1.23"
	Percent             int    // of the cap in force, 0..100
	AtCap               bool
	Stopped             bool   // the platform stop is on
	OwnerCap            string // the owner's own cap in dollars, "" when none
	// LabelUSD says "US dollars" at the cap field: the business uses another
	// currency (#1343).
	LabelUSD bool
	Features []AIFeatureUse
}

// AIFeatureUse is one feature's line on the AI spending card.
type AIFeatureUse struct {
	Name  string
	Calls int64
	Cost  string
}
