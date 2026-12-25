package services

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"aumkeeper/internal/repository"
)

func (s *ListImportService) planSuppliers(ctx context.Context, workspaceID int, plan *ListPlan, recs []listRec) error {
	have, err := s.Repo.Suppliers(ctx, workspaceID)
	if err != nil {
		return err
	}
	seen := map[string]string{}
	for _, h := range have {
		seen[nameKey(h.Name)] = "already in your suppliers"
	}
	for _, rec := range recs {
		row := ListRow{Line: rec.line, Outcome: ListAdd, cells: [][]string{rec.cells}}
		var in repository.SupplierInput
		lead, kind, problem := "", "", ""
		if rec.cols != nil {
			in = repository.SupplierInput{Name: rec.get("name"), ContactName: rec.get("contact"), Email: rec.get("email"), Phone: rec.get("phone"),
				Terms: rec.get("terms"), Notes: rec.get("notes"),
				Address: rec.get("address"), Website: rec.get("website"), AccountNumber: rec.get("account")}
			lead, kind = rec.get("lead"), rec.get("kind")
		} else {
			in.Name = rec.cells[0]
			for _, v := range rec.cells[1:] {
				f := &in.ContactName
				switch k := nameKey(v); {
				case v == "":
					continue
				case strings.Contains(v, "@"):
					f = &in.Email
				case strings.HasPrefix(k, "www.") || strings.HasPrefix(k, "http://") || strings.HasPrefix(k, "https://"):
					f = &in.Website
				case phoneLike(v):
					f = &in.Phone
				case strings.HasPrefix(k, "net ") || k == "cod" || k == "c.o.d." || k == "prepaid" || strings.HasPrefix(k, "due on"):
					f = &in.Terms
				}
				if *f != "" {
					problem = "This line has two details of the same kind. Put one supplier on each line, or name the columns on the first line."
				}
				*f = v
			}
		}
		leave := func(v *string, label string, limit int) {
			if len([]rune(*v)) > limit {
				*v = ""
				row.Notes = append(row.Notes, fmt.Sprintf("%s left out: it is longer than %d characters.", label, limit))
			}
		}
		leave(&in.ContactName, "Contact", 120)
		leave(&in.Terms, "Payment terms", 120)
		leave(&in.Phone, "Phone", 40)
		leave(&in.Notes, "Notes", 1000)
		leave(&in.Address, "Address", 300)
		leave(&in.Website, "Website", 200)
		leave(&in.AccountNumber, "Account number", 80)
		in.Kind = repository.SupplierKindInventory
		if kind != "" {
			if k, ok := supplierKindWords[nameKey(kind)]; ok {
				in.Kind = k
			} else {
				row.Notes = append(row.Notes, "Kind left out: write stock, running costs or both. It is added as stock for sale.")
			}
		}
		if in.Email != "" && !validEmail(in.Email) {
			in.Email = ""
			row.Notes = append(row.Notes, "Email left out: it is not an email address.")
		}
		if lead != "" {
			n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(nameKey(lead), "days"), "day")))
			if err != nil || n < 0 || n > 365 {
				row.Notes = append(row.Notes, "Lead time left out: write it in days, such as 7.")
			} else {
				in.LeadTimeDays = n
			}
		}
		in.Name = strings.Join(strings.Fields(in.Name), " ")
		row.Name, row.supplier = in.Name, in
		row.Details = []string{in.ContactName, in.Phone, in.Email, in.Terms}
		if in.LeadTimeDays > 0 {
			row.Details = append(row.Details, fmt.Sprintf("%d days to deliver", in.LeadTimeDays))
		}
		switch in.Kind {
		case repository.SupplierKindNonInventory:
			row.Details = append(row.Details, "Running costs")
		case repository.SupplierKindBoth:
			row.Details = append(row.Details, "Stock and running costs")
		}
		row.Details = append(row.Details, in.Address, in.Website)
		if in.AccountNumber != "" {
			row.Details = append(row.Details, "Account "+in.AccountNumber)
		}
		where, dup := seen[nameKey(in.Name)]
		switch {
		case problem != "":
			row.Outcome, row.Reason = ListFix, problem
		case in.Name == "":
			row.Outcome, row.Reason = ListFix, "Enter the supplier's name."
		case len([]rune(in.Name)) > 120:
			row.Outcome, row.Reason = ListFix, "Keep the name to 120 characters."
		case dup:
			row.Outcome, row.Reason = ListSkip, "This supplier is "+where+"."
		default:
			seen[nameKey(in.Name)] = fmt.Sprintf("already on line %d", rec.line)
		}
		plan.Rows = append(plan.Rows, row)
	}
	return nil
}

// supplierKindWords are the ways a list says what kind a supplier is.
var supplierKindWords = map[string]string{
	"stock": repository.SupplierKindInventory, "stock for sale": repository.SupplierKindInventory, "inventory": repository.SupplierKindInventory,
	"running costs": repository.SupplierKindNonInventory, "expenses": repository.SupplierKindNonInventory,
	"non-inventory": repository.SupplierKindNonInventory, "non inventory": repository.SupplierKindNonInventory, "non_inventory": repository.SupplierKindNonInventory,
	"both": repository.SupplierKindBoth, "stock and running costs": repository.SupplierKindBoth,
}

func init() {
	listHeadings[ListSuppliers] = map[string]string{
		"supplier": "name", "supplier name": "name", "vendor": "name", "vendor name": "name", "name": "name", "company": "name", "company name": "name", "distributor": "name",
		"contact": "contact", "contact name": "contact", "contact person": "contact", "sales rep": "contact", "rep": "contact",
		"email": "email", "e-mail": "email", "email address": "email",
		"phone": "phone", "phone number": "phone", "telephone": "phone", "mobile": "phone", "cell": "phone",
		"terms": "terms", "payment terms": "terms",
		"lead time": "lead", "lead days": "lead", "lead time days": "lead", "days to deliver": "lead", "delivery days": "lead",
		"notes": "notes", "note": "notes", "comments": "notes",
		"kind": "kind", "type": "kind", "supplier kind": "kind", "supplier type": "kind", "vendor type": "kind",
		"address": "address", "street address": "address",
		"website": "website", "web": "website", "url": "website", "web site": "website",
		"account number": "account", "account no": "account", "our account number": "account", "your account number": "account", "customer number": "account",
	}
}
