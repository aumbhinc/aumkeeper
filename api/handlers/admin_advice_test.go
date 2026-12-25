package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/growth"
	"aumkeeper/internal/repository"
)

func TestAdminAdviceShowsNothingAboutAFewShops(t *testing.T) {
	score := repository.AdviceScore{Businesses: 9, MeasuredBusinesses: 4, Measured: 40, Rose: 31, Fell: 9, TooEarly: 88, ApprovedBusinesses: 4, ForecastBusinesses: 4, ForecastProducts: 77, ForecastClose: 66,
		Kinds: []repository.AdviceKindScore{{Kind: "reorder", Approved: 12, Businesses: 5}, {Kind: "overdue", Approved: 23, Businesses: 4}}}
	h := NewAdminAdviceHandler(AdminAdvice{
		IsAdmin: func(e string) bool { return e == "staff@aumkeeper.test" },
		Score:   func(context.Context, time.Time) (repository.AdviceScore, error) { return score, nil },
		Timing: func(context.Context) ([]growth.TaskRow, error) {
			return []growth.TaskRow{{Task: "find-reorder", Method: "dashboard", FirstTried: 5, FirstFinished: 5, FirstSeconds: 90}, {Task: "find-reorder", Method: "direct", FirstTried: 5, FirstFinished: 4, FirstSeconds: 21},
				{Task: "find-loss", Method: "dashboard", FirstTried: 5, FirstFinished: 5, FirstSeconds: 100}, {Task: "find-loss", Method: "direct", FirstTried: 50, FirstFinished: 5, FirstSeconds: 40}}, nil
		},
		AICost: func(context.Context) (domain.AIEconomics, error) { return domain.AIEconomics{}, nil },
	})
	get := func(email string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, AdminAdvicePath, nil)
		r = r.WithContext(WithAccount(r.Context(), domain.Account{User: domain.User{ID: 1, Email: email}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("owner@shop.test"); w.Code != http.StatusNotFound {
		t.Errorf("an owner got %d", w.Code)
	}
	body := get("staff@aumkeeper.test").Body.String()
	for _, never := range []string{"overdue", ">23<", "higher 31", "66 sold within", "21 s", ": 88.", "60 s"} {
		if strings.Contains(body, never) {
			t.Errorf("a figure with too few behind it: %q", never)
		}
	}
	for _, want := range []string{"reorder", "4 of 5 businesses have a result", "1 kind not shown", "Not known yet", "40 s (5 people, 10% finished)", "None claimed: fewer finished the new way"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	score.MeasuredBusinesses = 5
	if body = get("staff@aumkeeper.test").Body.String(); !strings.Contains(body, "higher 31, lower 9, the same 0, of 40 measured") {
		t.Error("results of five businesses aren't shown")
	}
}
