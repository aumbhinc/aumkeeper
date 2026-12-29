package handlers

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/advice"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

type fakeAdvice struct{ notCounted int }

func (f fakeAdvice) Facts(context.Context, int, int, time.Time) (*advice.Facts, error) {
	return &advice.Facts{NotCounted: f.notCounted, Money: currency.For("USD").Cents}, nil
}

func (fakeAdvice) Brief(context.Context, int, int, time.Time, advice.Span) (repository.Brief, error) {
	return repository.Brief{}, nil
}

func (fakeAdvice) Decisions(context.Context, int, int, time.Time) ([]advice.Decision, error) {
	return nil, nil
}

func (fakeAdvice) Decide(context.Context, int, int, time.Time, repository.Answer) error { return nil }

// The page says once how many products have no stock advice because nobody
// has counted them, and links to Count stock (#1650).
func TestAdvicePageSaysWhatIsNotCounted(t *testing.T) {
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	for n, want := range map[int]string{
		0:    "",
		1:    "1 product has not been counted yet, so there is no stock advice for it.",
		1200: "1200 products have not been counted yet, so there is no stock advice for them.",
	} {
		req := httptest.NewRequest(http.MethodGet, AdvicePath, nil)
		req = req.WithContext(WithAccount(req.Context(), domain.Account{User: domain.User{ID: 7}, Workspace: &domain.Workspace{ID: 3, Name: "Shop"}, Role: domain.RoleOwner}))
		rec := httptest.NewRecorder()
		NewAdviceHandler(render.NewRenderer(tpl, false), fakeAdvice{n}).ServeHTTP(rec, req)
		body := rec.Body.String()
		linked := strings.Contains(body, `href="/products/counts">Count stock</a>`)
		if rec.Code != http.StatusOK || !strings.Contains(body, want) || linked != (n > 0) || (n == 0 && strings.Contains(body, "counted yet")) {
			t.Errorf("%d not counted: %d, linked %v", n, rec.Code, linked)
		}
	}
}
