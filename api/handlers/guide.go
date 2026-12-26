package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

type GuideModel interface {
	Guide(context.Context, string, bool) (string, error)
}

// GuideBusinessDailyLimit is how many guide calls one business may make a
// day. It sits inside the service-wide daily budget, so one business cannot
// use up everyone's allowance, and the total never exceeds that budget (#547).
const GuideBusinessDailyLimit = 100

// GuideHandler answers guide questions. perBusiness caps each business
// (GuideBusinessDailyLimit a day); budget is the service-wide ceiling. A
// business over its own limit is refused before the shared count is used.
func GuideHandler(model GuideModel, budget, perBusiness *RateLimiter) http.HandlerFunc {
	return GuideHandlerWithGrounding(model, budget, perBusiness, nil)
}

// GuideHandlerWithGrounding is GuideHandler that also gives a signed-in
// question the session business's own records, each with its source
// (#902). Field drafts get the profile only. A nil grounder gives none.
func GuideHandlerWithGrounding(model GuideModel, budget, perBusiness *RateLimiter, grounder *GuideGrounder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "Expected JSON POST", 400)
			return
		}
		var input struct {
			Question string `json:"question"`
			Draft    bool   `json:"draft"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(input.Question) == "" || len([]rune(input.Question)) > 600 {
			http.Error(w, "Invalid question", 400)
			return
		}
		// The route sits behind RequireFeature, which guarantees a workspace.
		// Without one there is only the shared budget.
		acct, signedIn := AccountFrom(r.Context())
		if signedIn && acct.Workspace != nil && perBusiness != nil {
			if !perBusiness.Allow("ws:" + strconv.Itoa(acct.Workspace.ID)) {
				http.Error(w, "Daily limit reached", http.StatusTooManyRequests)
				return
			}
		}
		if !budget.Allow("all") {
			http.Error(w, "Daily limit reached", http.StatusTooManyRequests)
			return
		}
		const wait = 15 * time.Second
		allowSlowModel(w, wait) // the server's own limit is shorter (#1636)
		ctx, cancel := context.WithTimeout(r.Context(), wait)
		defer cancel()
		// A signed-in question is answered for the session's workspace
		// (#900). The workspace comes from the session only; the body
		// cannot name one. Without a workspace the model gets none.
		if signedIn && acct.Workspace != nil && !acct.IsStore() {
			ctx = assistant.WithWorkspaceContext(ctx, assistant.WorkspaceContext{
				WorkspaceID: acct.Workspace.ID, Name: acct.Workspace.Name, Industry: acct.Workspace.Industry,
				TeamSize: acct.Workspace.TeamSize, State: acct.Workspace.State, TimeZone: acct.Workspace.TimeZone, Role: acct.Role,
				Business: businessOf(acct),
				Facts:    groundFacts(ctx, grounder, acct, input.Draft),
			})
		}
		answer, err := model.Guide(ctx, input.Question, input.Draft)
		if err != nil {
			// Out of time, not out of detail: the page must not ask for more
			// words, which would be another paid request (#1659).
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				http.Error(w, "Guide took too long", http.StatusGatewayTimeout)
				return
			}
			http.Error(w, "Guide unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, answer)
	}
}

func groundFacts(ctx context.Context, g *GuideGrounder, acct domain.Account, draft bool) []assistant.ContextFact {
	if g == nil || draft {
		return nil
	}
	return g.Facts(ctx, acct)
}
