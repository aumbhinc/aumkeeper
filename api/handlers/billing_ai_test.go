package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/domain"
)

type fakeAISpend struct {
	usage  aispend.Usage
	err    error
	setWS  int
	setBy  int
	setCap *int64
	calls  int
}

func (f *fakeAISpend) Usage(context.Context, domain.Workspace) (aispend.Usage, error) {
	return f.usage, nil
}

func (f *fakeAISpend) SetOwnerCap(_ context.Context, ws, userID int, cents *int64) error {
	f.calls++
	f.setWS, f.setBy, f.setCap = ws, userID, cents
	return f.err
}

func TestParseDollars(t *testing.T) {
	for in, want := range map[string]int64{"12": 1200, "12.5": 1250, "$12.50": 1250, "US$12.50": 1250, " 0 ": 0, "0.05": 5} {
		if got, ok := parseDollars(in); !ok || got != want {
			t.Errorf("%q: %d %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "abc", "-1", "1.234", "12,50", ".5", "99999999", "-0.50", "1.+5", "1.-5", "+1", "-0"} {
		if _, ok := parseDollars(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAIUsageView(t *testing.T) {
	five := int64(500)
	v := aiUsageView(aispend.Usage{SpentCents: 750, PlanCapCents: 1500, OwnerCapCents: &five, CapCents: 500,
		Features: []aispend.FeatureUse{{Feature: "command", Calls: 3, Cents: 700}, {Feature: "new_thing", Calls: 1, Cents: 50}}}, "USD")
	if v.Spent != "$7.50" || v.Cap != "$5.00" || v.PlanCap != "$15.00" || v.Percent != 100 || !v.AtCap || v.OwnerCap != "5.00" ||
		v.Features[0].Name != "Aum command bar" || v.Features[1].Name != "new_thing" || v.Features[0].Cost != "$7.00" {
		t.Errorf("%+v", v)
	}
	if v := aiUsageView(aispend.Usage{SpentCents: 0, CapCents: 0}, ""); v.Percent != 0 || !v.AtCap {
		t.Errorf("zero cap: %+v", v)
	}
}

// Only an owner or admin sets the cap, for the business they are signed in
// to; the value reaches the guard as cents; an empty field clears it.
func TestSetAICap(t *testing.T) {
	f := &fakeAISpend{}
	h := &BillingHandler{AISpend: f}
	post := func(acct domain.Account, value string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/billing/ai-cap", strings.NewReader(url.Values{"cap_dollars": {value}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.setAICap(rec, req, acct)
		return rec.Header().Get("Location")
	}
	owner := domain.Account{User: domain.User{ID: 5}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	if loc := post(owner, "12.50"); loc != "/billing?msg=aicap#ai-usage" || f.setWS != 7 || f.setBy != 5 || f.setCap == nil || *f.setCap != 1250 {
		t.Errorf("owner: %q %+v", loc, f)
	}
	if post(owner, ""); f.setCap != nil {
		t.Error("an empty field should clear the cap")
	}
	f.calls = 0
	if loc := post(owner, "lots"); loc != "/billing?err=aicap#ai-usage" || f.calls != 0 {
		t.Errorf("bad value: %q, %d calls", loc, f.calls)
	}
	member := domain.Account{User: domain.User{ID: 6}, Role: domain.RoleMember, Workspace: &domain.Workspace{ID: 7}}
	if loc := post(member, "1"); loc != "/billing?err=forbidden" || f.calls != 0 {
		t.Errorf("member: %q, %d calls", loc, f.calls)
	}
	f.err = aispend.ErrNotManager
	if loc := post(owner, "1"); loc != "/billing?err=forbidden" {
		t.Errorf("refused by the database: %q", loc)
	}
	f.err = errors.New("db")
	if loc := post(owner, "1"); loc != "/billing?err=aicap#ai-usage" {
		t.Errorf("db error: %q", loc)
	}
}
