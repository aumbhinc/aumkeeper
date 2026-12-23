package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCredentialStatusIsVerifiedOnlyByARecordedVerification(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	today := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	yesterday := today.AddDate(0, 0, -1)
	for _, c := range []struct {
		name string
		cred Credential
		want CredentialStatus
	}{
		{"declared only", Credential{}, CredentialUnverified},
		{"verified", Credential{LastOutcome: VerificationVerified}, CredentialVerified},
		{"rejected", Credential{LastOutcome: VerificationRejected}, CredentialRejected},
		{"revoked after verify", Credential{LastOutcome: VerificationRevoked}, CredentialRevoked},
		{"unknown outcome", Credential{LastOutcome: "self-verified"}, CredentialUnverified},
		{"verified, expires today", Credential{LastOutcome: VerificationVerified, ExpiresOn: &today}, CredentialVerified},
		{"verified, expired yesterday", Credential{LastOutcome: VerificationVerified, ExpiresOn: &yesterday}, CredentialExpired},
		{"unverified, expired", Credential{ExpiresOn: &yesterday}, CredentialExpired},
	} {
		if got := c.cred.Status(now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := (Credential{}).StatusLabel(now); !strings.Contains(got, "Unverified") {
		t.Errorf("declared label = %q, want it to say unverified", got)
	}
}

func TestInfluencerInputValidation(t *testing.T) {
	ok, err := InfluencerInput{DisplayName: "  Ana Ruiz ", Classification: "accountant", Summary: " Books "}.Normalize()
	if err != nil || ok.DisplayName != "Ana Ruiz" || ok.Summary != "Books" {
		t.Fatalf("normalize = %+v, %v", ok, err)
	}
	for _, in := range []InfluencerInput{
		{DisplayName: " ", Classification: "accountant"},
		{DisplayName: "A", Classification: "influencer-with-followers"},
		{DisplayName: strings.Repeat("a", 121), Classification: "mentor"},
		{DisplayName: "A", Classification: "mentor", Summary: strings.Repeat("s", 2001)},
	} {
		if _, err := in.Normalize(); !errors.Is(err, ErrInvalidInfluencer) {
			t.Errorf("%+v accepted", in)
		}
	}
	for _, c := range Classifications {
		if !c.Valid() || c.Label() == "" {
			t.Errorf("classification %q has no label", c)
		}
	}
}

func TestCredentialInputValidation(t *testing.T) {
	if _, err := (CredentialInput{Kind: "license", Title: "CPA"}).Normalize(); err != nil {
		t.Fatal(err)
	}
	for _, in := range []CredentialInput{
		{Kind: "license", Title: "  "},
		{Kind: "followers", Title: "10k followers"},
		{Kind: "degree", Title: "BS", Region: strings.Repeat("r", 81)},
	} {
		if _, err := in.Normalize(); !errors.Is(err, ErrInvalidInfluencer) {
			t.Errorf("%+v accepted", in)
		}
	}
}
