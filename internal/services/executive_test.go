package services

import (
	"context"
	"math"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type fakePayRates struct {
	fakeRepo
	rates map[int]domain.PayRate
}

func (f *fakePayRates) PayRates(context.Context, int) (map[int]domain.PayRate, error) {
	return f.rates, nil
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestWeeklyPay(t *testing.T) {
	cases := map[string]float64{"hourly": 0, "weekly": 1000, "biweekly": 500, "monthly": 1000 * 12.0 / 52, "": 1000 * 12.0 / 52, "salary": 1000.0 / 52}
	for freq, want := range cases {
		if got := WeeklyPay(domain.PayRate{Wage: 1000, Frequency: freq}); !near(got, want) {
			t.Errorf("%q: got %.2f, want %.2f", freq, got, want)
		}
	}
}

func TestLaborCost(t *testing.T) {
	ts := Timesheet{Rows: []TimesheetRow{
		{StaffID: 1, Total: 44 * time.Hour, Overtime: 4 * time.Hour}, // hourly, $20
		{StaffID: 2, Total: 10 * time.Hour},                          // hourly, no wage
		{StaffID: 3, Total: 40 * time.Hour},                          // weekly salary: not paid by the hour
	}}
	rates := map[int]domain.PayRate{
		1: {StaffID: 1, Wage: 20, Frequency: "hourly", Status: "active"},
		2: {StaffID: 2, Frequency: "hourly", Status: "active"},
		3: {StaffID: 3, Wage: 1000, Frequency: "weekly", Status: "active"},
		4: {StaffID: 4, Wage: 1000, Frequency: "weekly", Status: "inactive"},
	}
	cost, unpriced := LaborCost(ts, rates, 0.5)
	// 40h × $20 + 4h × $30 + half of $1000 for the active salaried staff member.
	if want := 800.0 + 120 + 500; !near(cost, want) || unpriced != 1 {
		t.Errorf("cost %.2f unpriced %d, want %.2f and 1", cost, unpriced, want)
	}
}

func TestExecutiveSummary(t *testing.T) {
	loc := chicago(t)
	at := func(day, h int) time.Time { return time.Date(2026, 12, day, h, 0, 0, 0, loc) }
	now := at(9, 12) // Wednesday Dec 9, noon

	staff := &fakePayRates{rates: map[int]domain.PayRate{
		1: {StaffID: 1, Wage: 20, Frequency: "hourly", Status: "active"},
		2: {StaffID: 2, Wage: 25, Frequency: "hourly", Status: "active"},
		3: {StaffID: 3, Frequency: "hourly", Status: "inactive"},
	}}
	entries := newFakeEntries()
	add := func(staffID int, name string, in, out time.Time) {
		e := shift(staffID, name, in, out)
		e.ID = len(entries.all) + 1
		entries.all = append(entries.all, e)
		if out.IsZero() {
			entries.open[staffID] = e
		}
	}
	// This week: Jane works 12h Mon, 12h Tue, 10h Wed so far (open shift since 02:00).
	add(1, "Jane Doe", at(7, 6), at(7, 18))
	add(1, "Jane Doe", at(8, 6), at(8, 18))
	add(1, "Jane Doe", at(9, 2), time.Time{})
	// Raj: 8h Monday.
	add(2, "Raj Patel", at(7, 9), at(7, 17))
	// Last week: Raj 8h Mon Nov 30, and 8h Wed Dec 2 08:00–16:00, of which
	// only 08:00–12:00 is before "now" last week.
	lastMon := time.Date(2026, 11, 30, 9, 0, 0, 0, loc)
	add(2, "Raj Patel", lastMon, lastMon.Add(8*time.Hour))
	add(2, "Raj Patel", time.Date(2026, 12, 2, 8, 0, 0, 0, loc), time.Date(2026, 12, 2, 16, 0, 0, 0, loc))

	customers := &fakeCustomerRepo{created: []domain.Customer{
		{ID: 1, CreatedAt: at(1, 10)}, // last week, before the same point
		{ID: 2, CreatedAt: at(3, 10)}, // last week, after the same point
		{ID: 3, CreatedAt: at(8, 10)}, // this week
	}}

	svc := NewExecutiveService(staff, entries, customers)
	svc.now = func() time.Time { return now }
	sum, err := svc.Summary(context.Background(), 1, loc)
	if err != nil {
		t.Fatal(err)
	}

	if sum.ActiveStaff != 2 || sum.OnClock != 1 {
		t.Errorf("active %d on clock %d, want 2 and 1", sum.ActiveStaff, sum.OnClock)
	}
	if sum.ThisWeek.Total != 42*time.Hour || sum.LastWeek.Total != 12*time.Hour {
		t.Errorf("hours this week %s last week %s, want 42h and 12h", sum.ThisWeek.Total, sum.LastWeek.Total)
	}
	if sum.LastWeekFull.Total != 16*time.Hour {
		t.Errorf("full last week %s, want 16h", sum.LastWeekFull.Total)
	}
	if want := 2.5 / 7; !near(sum.Elapsed, want) {
		t.Errorf("elapsed %.4f, want %.4f", sum.Elapsed, want)
	}
	// Jane 34h × $20, Raj 8h × $25.
	if !near(sum.LaborCost, 34*20+8*25) || !near(sum.LastLaborCost, 12*25) {
		t.Errorf("labor cost %.2f last %.2f", sum.LaborCost, sum.LastLaborCost)
	}
	if sum.Customers != 3 || sum.NewCustomers != 1 || sum.LastNewCustomers != 1 {
		t.Errorf("customers %d new %d last %d", sum.Customers, sum.NewCustomers, sum.LastNewCustomers)
	}
	if len(sum.OvertimeWatch) != 1 || sum.OvertimeWatch[0].Name != "Jane Doe" || !sum.OvertimeWatch[0].OpenShift {
		t.Errorf("overtime watch: %+v", sum.OvertimeWatch)
	}
	if len(sum.TopStaff) != 2 || sum.TopStaff[0].Name != "Jane Doe" || sum.TopStaff[1].Name != "Raj Patel" {
		t.Errorf("top staff: %+v", sum.TopStaff)
	}

	if _, err := svc.Summary(context.Background(), 0, loc); err != ErrNoWorkspace {
		t.Errorf("no workspace: got %v", err)
	}
}
