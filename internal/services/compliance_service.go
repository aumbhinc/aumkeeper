package services

import (
	"context"
	"sort"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Compliance thresholds.
const (
	StaleOrderDays    = 14 // open orders older than this are flagged
	PayrollCheckWeeks = 8  // recent ended weeks checked for pay runs
)

type ComplianceService struct {
	repo repository.ComplianceRepository
	loc  *time.Location
	now  func() time.Time
}

func NewComplianceService(repo repository.ComplianceRepository, loc *time.Location) *ComplianceService {
	if loc == nil {
		loc = time.UTC
	}
	return &ComplianceService{repo: repo, loc: loc, now: time.Now}
}

// Checks returns the checklist: failing checks first (by severity), then
// passing ones.
func (s *ComplianceService) Checks(ctx context.Context, workspaceID int) ([]domain.ComplianceCheck, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	y, m, dd := s.now().In(s.loc).Date()
	today := time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)
	thisMonday := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
	var weeks []time.Time
	for i := 1; i <= PayrollCheckWeeks; i++ {
		weeks = append(weeks, thisMonday.AddDate(0, 0, -7*i))
	}

	d, err := s.repo.Data(ctx, workspaceID, today, today.AddDate(0, 0, -StaleOrderDays), weeks, s.loc.String())
	if err != nil {
		return nil, err
	}

	var unpaid []string
	for _, w := range d.UnpaidWeeks {
		unpaid = append(unpaid, w.Format("Jan 2")+" – "+w.AddDate(0, 0, 6).Format("Jan 2"))
	}
	checks := []domain.ComplianceCheck{
		check("ssn", "Staff", domain.SeverityHigh, "Staff without an SSN",
			"Payroll tax filings need each employee's SSN. Add it to their staff record.", "/staffs", d.MissingSSN),
		check("pay", "Staff", domain.SeverityHigh, "Staff without a wage or pay frequency",
			"Pay runs can't calculate pay for them. Set a wage and pay frequency.", "/staffs", d.MissingPay),
		check("unpaid-weeks", "Payroll", domain.SeverityHigh, "Weeks with hours but no pay run",
			"Staff clocked hours in these weeks but no pay run covers them. Create the pay runs.", "/payroll", unpaid),
		check("overdue", "Sales", domain.SeverityMedium, "Overdue invoices",
			"Follow up with the customer, then mark the invoice paid or void it.", "/invoices", d.OverdueInvoices),
		check("address", "Staff", domain.SeverityMedium, "Staff without a full address",
			"W-2s are mailed to the employee's address. Add street, city, state and ZIP.", "/staffs", d.MissingAddress),
		check("stale-orders", "Sales", domain.SeverityLow, "Orders open for more than 14 days",
			"Mark them fulfilled, or cancel them to put the stock back.", "/orders", d.StaleOrders),
		check("low-stock", "Inventory", domain.SeverityLow, "Products at or below reorder level",
			"Reorder these products before they run out.", "/products", d.LowStock),
		check("phone", "Staff", domain.SeverityLow, "Staff without a phone number",
			"Add a phone number so you can reach them.", "/staffs", d.MissingPhone),
	}

	rank := map[string]int{domain.SeverityHigh: 0, domain.SeverityMedium: 1, domain.SeverityLow: 2}
	sort.SliceStable(checks, func(i, j int) bool {
		fi, fj := checks[i].Count > 0, checks[j].Count > 0
		if fi != fj {
			return fi
		}
		return rank[checks[i].Severity] < rank[checks[j].Severity]
	})
	return checks, nil
}

func check(key, area, severity, title, fix, link string, affected []string) domain.ComplianceCheck {
	c := domain.ComplianceCheck{Key: key, Area: area, Severity: severity, Title: title, Fix: fix, Link: link, Count: len(affected)}
	if len(affected) > 5 {
		affected = affected[:5]
	}
	c.Examples = affected
	return c
}
