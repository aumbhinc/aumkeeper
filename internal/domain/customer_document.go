package domain

import "time"

// Kinds of customer documents.
const (
	DocResaleCertificate = "resale_certificate"
	DocBusinessLicense   = "business_license"
	DocTaxID             = "tax_id"
	DocW9                = "w9"
	DocCreditApplication = "credit_application"
	DocOther             = "other"
)

// CustomerDocKinds lists document kinds in the order forms show them.
var CustomerDocKinds = []string{DocResaleCertificate, DocBusinessLicense, DocTaxID, DocW9, DocCreditApplication, DocOther}

// CustomerDocLabel is the name shown for a document kind.
func CustomerDocLabel(kind string) string {
	switch kind {
	case DocResaleCertificate:
		return "Resale certificate"
	case DocBusinessLicense:
		return "Business license"
	case DocTaxID:
		return "EIN or tax ID letter"
	case DocW9:
		return "W-9"
	case DocCreditApplication:
		return "Credit application"
	case DocOther:
		return "Other document"
	}
	return ""
}

// ValidCustomerDocKind reports whether kind is a known document kind.
func ValidCustomerDocKind(kind string) bool { return CustomerDocLabel(kind) != "" }

// CustomerDocument is one document on file for a customer. Data is only
// loaded when the file itself is served.
type CustomerDocument struct {
	ID, WorkspaceID, CustomerID int
	Kind, Title                 string
	Number, IssuingState        string
	ExpiresOn                   *time.Time
	FileName, ContentType       string
	Size                        int
	Source                      string // "business" or "customer"
	VerifiedAt                  *time.Time
	CreatedAt                   time.Time
}

// Expired reports whether the document ran out before today.
func (d CustomerDocument) Expired(today time.Time) bool {
	return d.ExpiresOn != nil && d.ExpiresOn.Before(dateOnly(today))
}

// ExpiresWithin reports whether it runs out within days (and hasn't yet).
func (d CustomerDocument) ExpiresWithin(today time.Time, days int) bool {
	if d.ExpiresOn == nil || d.Expired(today) {
		return false
	}
	return !d.ExpiresOn.After(dateOnly(today).AddDate(0, 0, days))
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Resale certificate status for a customer.
const (
	ResaleOK         = "ok"         // verified, not expired
	ResaleExpiring   = "expiring"   // verified, runs out within 30 days
	ResaleUnverified = "unverified" // on file, not checked yet
	ResaleExpired    = "expired"    // only expired ones on file
	ResaleMissing    = "missing"    // none on file
)

// ResaleStatus sums up a customer's resale certificates: the best one wins.
func ResaleStatus(docs []CustomerDocument, today time.Time) string {
	best := ResaleMissing
	rank := map[string]int{ResaleMissing: 0, ResaleExpired: 1, ResaleUnverified: 2, ResaleExpiring: 3, ResaleOK: 4}
	for _, d := range docs {
		if d.Kind != DocResaleCertificate {
			continue
		}
		s := ResaleUnverified
		switch {
		case d.Expired(today):
			s = ResaleExpired
		case d.VerifiedAt == nil:
			s = ResaleUnverified
		case d.ExpiresWithin(today, 30):
			s = ResaleExpiring
		default:
			s = ResaleOK
		}
		if rank[s] > rank[best] {
			best = s
		}
	}
	return best
}

// CustomerDocRequest is a link sent to a customer to upload documents.
type CustomerDocRequest struct {
	ID, WorkspaceID, CustomerID int
	Kinds                       []string
	Message                     string
	ExpiresAt, CreatedAt        time.Time
	LastUploadAt                *time.Time
}
