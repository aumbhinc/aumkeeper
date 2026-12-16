package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type subsFake struct {
	sub domain.Subscription
	err error
}

func (f subsFake) Get(context.Context, int) (domain.Subscription, error) { return f.sub, f.err }

type grantsFake struct {
	g   domain.IntroGrant
	err error
}

func (f grantsFake) IntroGrant(context.Context, int) (domain.IntroGrant, error) { return f.g, f.err }

// AumPlans gives Aum's objective worker the same answer a signed-in request
// gets (#641), read fresh for the workspace, failing closed on errors.
func TestAumPlansAllowsAum(t *testing.T) {
	defer func(v bool) { domain.EarlyAccess = v }(domain.EarlyAccess)
	domain.EarlyAccess = false
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	ents := func(g grantsFake) *EntitlementService {
		return &EntitlementService{Grants: g, Now: func() time.Time { return now }}
	}
	active := domain.Subscription{Status: domain.SubActive, Plan: domain.PlanIntelligent}
	cases := []struct {
		name    string
		subs    subsFake
		grants  grantsFake
		want    bool
		wantErr bool
	}{
		{name: "paid Intelligent", subs: subsFake{sub: active}, want: true},
		{name: "cancelled plan", subs: subsFake{sub: domain.Subscription{Status: domain.SubCanceled, Plan: domain.PlanIntelligent}}, want: false},
		{name: "legacy standard plan maps to Intelligent", subs: subsFake{sub: domain.Subscription{Status: domain.SubActive, Plan: domain.PlanStandard}}, want: true},
		{name: "unknown plan is Free", subs: subsFake{sub: domain.Subscription{Status: domain.SubActive, Plan: "basic"}}, want: false},
		{name: "complimentary month running", subs: subsFake{sub: domain.Subscription{Status: domain.SubTrialing, Plan: "trial"}},
			grants: grantsFake{g: domain.IntroGrant{StartsAt: now.AddDate(0, 0, -3), EndsAt: now.AddDate(0, 0, 20)}}, want: true},
		{name: "complimentary month over", subs: subsFake{sub: domain.Subscription{Status: domain.SubTrialing, Plan: "trial"}},
			grants: grantsFake{g: domain.IntroGrant{StartsAt: now.AddDate(0, -2, 0), EndsAt: now.AddDate(0, -1, 0)}}, want: false},
		{name: "no subscription row is the sign-up trial", subs: subsFake{err: repository.ErrNotFound}, want: false},
		{name: "subscription read fails", subs: subsFake{err: errors.New("db down")}, wantErr: true},
		{name: "grant read fails", subs: subsFake{sub: active}, grants: grantsFake{err: errors.New("db down")}, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := AumPlans{Subs: c.subs, Ents: ents(c.grants)}.AllowsAum(context.Background(), 7)
			if (err != nil) != c.wantErr || (err == nil && got != c.want) {
				t.Errorf("AllowsAum = %v, %v; want %v (error %v)", got, err, c.want, c.wantErr)
			}
			if err != nil && got {
				t.Error("allowed on error")
			}
		})
	}
	domain.EarlyAccess = true
	if got, err := (AumPlans{Subs: subsFake{sub: domain.Subscription{Status: domain.SubCanceled}}, Ents: ents(grantsFake{})}).AllowsAum(context.Background(), 7); err != nil || !got {
		t.Errorf("early access: %v, %v", got, err)
	}
}
