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

	// Timesheet is the view model for the weekly timesheet page.
	Timesheet TimesheetView

	// ProductForm holds submitted values for the add product page.
	ProductForm ProductFormData
	// Products is the catalog list for the products page.
	Products []ProductRow
	// ProductsUnavailable is set when the catalog could not be loaded.
	ProductsUnavailable bool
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

// RenderStatus renders page with the given HTTP status code, e.g. 422 for a
// form that failed validation.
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
