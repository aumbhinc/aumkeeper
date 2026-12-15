package domain

import (
	"errors"
	"testing"
	"time"
)

func TestNoShowGrace(t *testing.T) {
	for _, tc := range []struct {
		in   int
		want time.Duration
	}{
		{0, 120 * time.Minute},
		{-5, 120 * time.Minute},
		{45, 45 * time.Minute},
		{MaxNoShowGraceMinutes, time.Duration(MaxNoShowGraceMinutes) * time.Minute},
		{MaxNoShowGraceMinutes + 1, 120 * time.Minute},
	} {
		if got := NoShowGrace(tc.in); got != tc.want {
			t.Errorf("NoShowGrace(%d) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestReviewNoShow(t *testing.T) {
	ready := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if got := ReviewNoShow(time.Time{}, ready.Add(48*time.Hour), 60, true); got.Due {
		t.Fatal("an order with no ready time must never be a no-show")
	}
	if got := ReviewNoShow(ready, ready.Add(59*time.Minute), 60, false); got.Due {
		t.Fatal("due before the grace period ended")
	}
	got := ReviewNoShow(ready, ready.Add(60*time.Minute), 60, false)
	if !got.Due || got.StaffReview || !got.At.Equal(ready.Add(time.Hour)) {
		t.Fatalf("at the end of grace: %+v", got)
	}
	if got := ReviewNoShow(ready, ready.Add(3*time.Hour), 60, true); !got.Due || !got.StaffReview {
		t.Fatalf("perishable goods need staff review: %+v", got)
	}
	// An unset grace falls back to the two-hour default.
	if got := ReviewNoShow(ready, ready.Add(119*time.Minute), 0, false); got.Due {
		t.Fatal("default grace not applied")
	}
}

func TestProposalExpiry(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	if got := ProposalExpiry(now, 0); !got.Equal(now.Add(DefaultProposalTTL)) {
		t.Errorf("default ttl: %v", got)
	}
	if got := ProposalExpiry(now, 48*time.Hour); !got.Equal(now.Add(DefaultProposalTTL)) {
		t.Errorf("over-long ttl must fall back: %v", got)
	}
	if got := ProposalExpiry(now, time.Hour); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("valid ttl: %v", got)
	}
}

func TestSubstitutionAnswer(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	open := SubstitutionProposal{Version: 2, State: ProposalOpen, ExpiresAt: now.Add(10 * time.Minute)}

	cases := []struct {
		name            string
		p               SubstitutionProposal
		version         int
		approve, accept bool
		at              time.Time
		wantState       string
		wantErr         error
	}{
		{"approve with consent", open, 2, true, true, now, ProposalApproved, nil},
		{"decline needs no consent", open, 2, false, false, now, ProposalDeclined, nil},
		{"approve without consent", open, 2, true, false, now, ProposalOpen, ErrProposalConsent},
		{"answer to an older version", open, 1, true, true, now, ProposalOpen, ErrProposalStale},
		{"answer to a newer version", open, 3, true, true, now, ProposalOpen, ErrProposalStale},
		{"late answer", open, 2, true, true, open.ExpiresAt, ProposalExpired, ErrProposalExpired},
		{"already approved", SubstitutionProposal{Version: 2, State: ProposalApproved, ExpiresAt: now.Add(time.Hour)}, 2, true, true, now, ProposalApproved, ErrProposalClosed},
		{"already withdrawn", SubstitutionProposal{Version: 2, State: ProposalWithdrawn, ExpiresAt: now.Add(time.Hour)}, 2, false, false, now, ProposalWithdrawn, ErrProposalClosed},
		{"stale beats expired only when still open", SubstitutionProposal{Version: 2, State: ProposalOpen, ExpiresAt: now.Add(-time.Minute)}, 1, true, true, now, ProposalExpired, ErrProposalExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, err := tc.p.Answer(tc.version, tc.approve, tc.accept, tc.at)
			if state != tc.wantState || !errors.Is(err, tc.wantErr) {
				t.Fatalf("got (%q, %v), want (%q, %v)", state, err, tc.wantState, tc.wantErr)
			}
		})
	}
}

func TestProposalEffective(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	p := SubstitutionProposal{Version: 1, State: ProposalOpen, ExpiresAt: now}
	if p.Effective(now.Add(-time.Second)) != ProposalOpen || p.Effective(now) != ProposalExpired {
		t.Fatal("an open proposal expires exactly at ExpiresAt")
	}
	done := SubstitutionProposal{State: ProposalDeclined, ExpiresAt: now.Add(-time.Hour)}
	if done.Effective(now) != ProposalDeclined {
		t.Fatal("an answered proposal keeps its state after the expiry time")
	}
}
