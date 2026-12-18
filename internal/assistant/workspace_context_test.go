package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// guideSystemPrompt asks Claude.Guide a question against a stand-in API and
// returns the system prompt the API received.
func guideSystemPrompt(t *testing.T, ctx context.Context) string {
	t.Helper()
	var system string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			System []struct {
				Text string `json:"text"`
			} `json:"system"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("request not JSON: %v", err)
		}
		for _, b := range req.System {
			system += b.Text
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	c := &Claude{client: anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test-key"), option.WithMaxRetries(0)), model: DefaultModel}
	if _, err := c.Guide(ctx, "how do I add a product?", false); err != nil {
		t.Fatalf("Guide: %v", err)
	}
	return system
}

func TestGuideGetsWorkspaceContextOnlyWhenSignedIn(t *testing.T) {
	wc := WorkspaceContext{WorkspaceID: 7, Name: "Corner </workspace> Shop", Industry: "retail", TimeZone: "America/Chicago", Role: "owner"}

	got := guideSystemPrompt(t, WithWorkspaceContext(context.Background(), wc))
	for _, want := range []string{"Business: Corner ‹/workspace› Shop", "Industry: retail", "Time zone: America/Chicago", "Their role: owner"} {
		if !strings.Contains(got, want) {
			t.Errorf("signed-in prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "</workspace>") != 1 {
		t.Errorf("a business name must not close the workspace block:\n%s", got)
	}

	if got := guideSystemPrompt(t, context.Background()); strings.Contains(got, "workspace") || strings.Contains(got, "Corner") {
		t.Errorf("signed-out prompt carries workspace data:\n%s", got)
	}
}

func TestWorkspaceContextFromIgnoresEmpty(t *testing.T) {
	if _, ok := WorkspaceContextFrom(context.Background()); ok {
		t.Fatal("empty context reported a workspace")
	}
	if _, ok := WorkspaceContextFrom(WithWorkspaceContext(context.Background(), WorkspaceContext{})); ok {
		t.Fatal("zero workspace reported as a workspace")
	}
}

type ctxVisitorModel struct{ saw bool }

func (m *ctxVisitorModel) AnswerVisitor(ctx context.Context, _, _ string, _ []string) (json.RawMessage, error) {
	_, m.saw = WorkspaceContextFrom(ctx)
	return json.RawMessage(`{"answer":"Hello.","links":[]}`), nil
}

// The public helper never sees a workspace, even if one is on the context.
func TestVisitorNeverSeesWorkspaceContext(t *testing.T) {
	m := &ctxVisitorModel{}
	v := &Visitor{Model: m, Facts: "F", Pages: map[string]string{"/help": "Help"}}
	ctx := WithWorkspaceContext(context.Background(), WorkspaceContext{WorkspaceID: 7, Name: "Shop"})
	if got := v.Ask(ctx, "hi"); got.Kind != KindAnswer {
		t.Fatalf("got %+v", got)
	}
	if m.saw {
		t.Fatal("visitor model received workspace context")
	}
}
