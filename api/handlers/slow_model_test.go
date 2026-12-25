package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/alerts"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
)

type slowModel struct{ d time.Duration }

func (m slowModel) AnswerVisitor(context.Context, string, string, []string) (json.RawMessage, error) {
	time.Sleep(m.d)
	return json.RawMessage(`{"answer":"Yes.","links":["/help"]}`), nil
}

func (m slowModel) Interpret(context.Context, assistant.Input) (json.RawMessage, error) {
	time.Sleep(m.d)
	return json.RawMessage(`{"intent":"unclear"}`), nil
}

func (m slowModel) Guide(context.Context, string, bool) (string, error) {
	time.Sleep(m.d)
	return "A draft.", nil
}

// A model answer slower than the server's WriteTimeout still arrives,
// through the wrappers the site puts around every page (#1582).
func TestSlowModelAnswersAreNotCutOff(t *testing.T) {
	const limit, slow = 100 * time.Millisecond, 300 * time.Millisecond
	acct := domain.Account{User: domain.User{ID: 1}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
	mux := http.NewServeMux()
	mux.Handle("/assistant/ask", &PublicAssistantHandler{Visitor: &assistant.Visitor{Model: slowModel{slow}, Facts: "f", Pages: PublicPages()}})
	mux.Handle("/assistant/command", NewAssistantHandler(&assistant.Router{Model: slowModel{slow}, Catalog: &stubCatalog{}}))
	mux.HandleFunc("/aum/sessions", (&AumSessionsHandler{Start: func(ctx context.Context, _ aum.Actor, _, _ string) (aum.Objective, error) {
		if _, bounded := ctx.Deadline(); !bounded {
			t.Error("planning has no time limit")
		}
		time.Sleep(slow)
		return aum.Objective{ID: 7}, nil
	}}).ServeStart)
	mux.Handle("/assistant/guide", GuideHandlerWithGrounding(slowModel{slow}, NewRateLimiter(10, time.Hour), nil, nil)) // #1636
	mux.HandleFunc("/plain", func(w http.ResponseWriter, _ *http.Request) { time.Sleep(slow); w.WriteHeader(http.StatusOK) })
	signedIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(WithAccount(r.Context(), acct)))
	})
	srv := httptest.NewUnstartedServer(httpsec.RequestID(httpsec.AccessLog(alerts.Middleware(nil, httpsec.BodyLimit(signedIn)))))
	srv.Config.WriteTimeout = limit
	srv.Start()
	defer srv.Close()
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	for _, c := range []struct{ path, ct, body string }{
		{"/assistant/ask", "application/json", `{"text":"does it work on a phone?"}`},
		{"/assistant/command", "application/json", `{"text":"hello there"}`},
		{"/assistant/guide", "application/json", `{"question":"describe my shop","draft":true}`},
		{"/aum/sessions", "application/x-www-form-urlencoded", "job=count&key=0123456789abcdef"},
	} {
		res, err := client.Post(srv.URL+c.path, c.ct, strings.NewReader(c.body))
		if err != nil {
			t.Errorf("%s: the answer was cut off: %v", c.path, err)
			continue
		}
		res.Body.Close()
		if res.StatusCode >= 400 {
			t.Errorf("%s: %d", c.path, res.StatusCode)
		}
	}
	// Every other page keeps the server's limit.
	if res, err := client.Post(srv.URL+"/plain", "text/plain", strings.NewReader("x")); err == nil {
		res.Body.Close()
		t.Error("an ordinary page outlived the server's limit")
	}
}
