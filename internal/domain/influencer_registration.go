package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Aum Influencer registration (#1209, AI01-1). A person registers once,
// whether or not they have a business; credentials they declare stay
// unverified until a platform admin records how they were checked.

// Classification is what kind of professional an Aum Influencer is.
type Classification string

// Classifications in display order. The stored values match the
// influencers.classification check constraint.
var Classifications = []Classification{
	"accountant", "developer", "consultant", "engineer", "creator",
	"mentor", "connector", "legal_professional", "other",
}

var classificationLabels = map[Classification]string{
	"accountant": "Accountant", "developer": "Developer", "consultant": "Consultant",
	"engineer": "Engineer", "creator": "Creator", "mentor": "Mentor",
	"connector": "Connector", "legal_professional": "Legal professional", "other": "Other professional",
}

// Label is the classification's display name, or "" when unknown.
func (c Classification) Label() string { return classificationLabels[c] }

// Valid reports whether c is a known classification.
func (c Classification) Valid() bool { _, ok := classificationLabels[c]; return ok }

// CredentialKind is the type of a declared credential.
type CredentialKind string

// CredentialKinds in display order, matching the check constraint.
var CredentialKinds = []CredentialKind{"license", "certification", "degree", "membership", "other"}

var credentialKindLabels = map[CredentialKind]string{
	"license": "Licence", "certification": "Certification", "degree": "Degree",
	"membership": "Professional membership", "other": "Other",
}

// Label is the kind's display name, or "" when unknown.
func (k CredentialKind) Label() string { return credentialKindLabels[k] }

// Valid reports whether k is a known kind.
func (k CredentialKind) Valid() bool { _, ok := credentialKindLabels[k]; return ok }

// Verification outcomes a platform admin can record.
const (
	VerificationVerified = "verified"
	VerificationRejected = "rejected"
	VerificationRevoked  = "revoked"
)

// MaxCredentials is how many live credentials one person may declare.
const MaxCredentials = 20

// ErrInvalidInfluencer is returned for input that would not be stored.
var ErrInvalidInfluencer = errors.New("invalid Aum Influencer details")

// InfluencerInput is what a person submits to register or update.
type InfluencerInput struct {
	DisplayName    string
	Classification Classification
	Summary        string
}

// Normalize trims the input and checks it against the stored limits.
func (in InfluencerInput) Normalize() (InfluencerInput, error) {
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.Summary = strings.TrimSpace(in.Summary)
	if n := utf8.RuneCountInString(in.DisplayName); n < 1 || n > 120 {
		return in, ErrInvalidInfluencer
	}
	if utf8.RuneCountInString(in.Summary) > 2000 || !in.Classification.Valid() {
		return in, ErrInvalidInfluencer
	}
	return in, nil
}

// CredentialInput is a credential the person declares.
type CredentialInput struct {
	Kind      CredentialKind
	Title     string
	Issuer    string
	Region    string
	ExpiresOn *time.Time
}

// Normalize trims the input and checks it against the stored limits.
func (in CredentialInput) Normalize() (CredentialInput, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Issuer = strings.TrimSpace(in.Issuer)
	in.Region = strings.TrimSpace(in.Region)
	if n := utf8.RuneCountInString(in.Title); n < 1 || n > 160 || !in.Kind.Valid() {
		return in, ErrInvalidInfluencer
	}
	if utf8.RuneCountInString(in.Issuer) > 160 || utf8.RuneCountInString(in.Region) > 80 {
		return in, ErrInvalidInfluencer
	}
	return in, nil
}

// Influencer is a registered Aum Influencer.
type Influencer struct {
	UserID         int
	Email          string
	DisplayName    string
	Classification Classification
	Summary        string
	CreatedAt      time.Time
	UpdatedAt      time.Time // the version an edit form was opened at
	WithdrawnAt    *time.Time
	Credentials    []Credential
}

// Active reports whether the registration has not been withdrawn.
func (i Influencer) Active() bool { return i.WithdrawnAt == nil }

// Credential is a declared credential with its latest verification, if any.
type Credential struct {
	ID         int64
	Kind       CredentialKind
	Title      string
	Issuer     string
	Region     string
	ExpiresOn  *time.Time
	DeclaredAt time.Time
	// LastOutcome, LastMethod, LastBy and LastAt describe the most recent
	// verification row; LastOutcome is "" when none was recorded.
	LastOutcome string
	LastMethod  string
	LastBy      string
	LastAt      *time.Time
}

// CredentialStatus is what may be shown about a credential.
type CredentialStatus string

// Credential statuses. Only CredentialVerified may be presented as verified.
const (
	CredentialUnverified CredentialStatus = "unverified"
	CredentialVerified   CredentialStatus = "verified"
	CredentialRejected   CredentialStatus = "rejected"
	CredentialRevoked    CredentialStatus = "revoked"
	CredentialExpired    CredentialStatus = "expired"
)

// Status is the credential's status at now. A credential is verified only
// while its latest verification says so and it has not expired; nothing a
// person declares makes it verified.
func (c Credential) Status(now time.Time) CredentialStatus {
	if c.ExpiresOn != nil && !now.Before(c.ExpiresOn.AddDate(0, 0, 1)) {
		return CredentialExpired
	}
	switch c.LastOutcome {
	case VerificationVerified:
		return CredentialVerified
	case VerificationRejected:
		return CredentialRejected
	case VerificationRevoked:
		return CredentialRevoked
	}
	return CredentialUnverified
}

// StatusLabel is the wording shown next to a credential.
func (c Credential) StatusLabel(now time.Time) string {
	switch c.Status(now) {
	case CredentialVerified:
		return "Verified by AumKeeper"
	case CredentialRejected:
		return "Not verified (checked, could not be confirmed)"
	case CredentialRevoked:
		return "Verification withdrawn"
	case CredentialExpired:
		return "Expired"
	}
	return "Unverified (self-declared)"
}
