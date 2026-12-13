package domain

import "time"

// Status of one document kind for a customer, in the order staff act on it.
// Verified wins over received, which wins over requested, then expired,
// then missing.
const (
	KindVerified  = "verified"
	KindReceived  = "received"
	KindRequested = "requested"
	KindExpired   = "expired"
	KindMissing   = "missing"
)

// KindStatus is the checklist line for one document kind.
type KindStatus struct {
	Kind   string
	Status string
}

// NextAction says what staff should do for a status. Empty when nothing
// is needed.
func NextAction(status string) string {
	switch status {
	case KindMissing:
		return "Ask the customer to upload it."
	case KindRequested:
		return "Waiting on the customer. Resend or cancel the link if it has gone stale."
	case KindReceived:
		return "Check it, then mark it verified."
	case KindExpired:
		return "Ask the customer for a new one."
	}
	return ""
}

// KindStatuses sums up each document kind a customer's paperwork covers,
// in the order forms show them (free-form "other" documents are skipped).
// requested holds the kinds that an open upload link asks for.
func KindStatuses(docs []CustomerDocument, requested map[string]bool, today time.Time) []KindStatus {
	var out []KindStatus
	for _, kind := range CustomerDocKinds {
		if kind == DocOther {
			continue
		}
		var haveValid, haveVerified, haveExpired bool
		for _, d := range docs {
			if d.Kind != kind {
				continue
			}
			if d.Expired(today) {
				haveExpired = true
				continue
			}
			haveValid = true
			if d.VerifiedAt != nil {
				haveVerified = true
			}
		}
		status := KindMissing
		switch {
		case haveVerified:
			status = KindVerified
		case haveValid:
			status = KindReceived
		case requested[kind]:
			status = KindRequested
		case haveExpired:
			status = KindExpired
		}
		out = append(out, KindStatus{Kind: kind, Status: status})
	}
	return out
}
