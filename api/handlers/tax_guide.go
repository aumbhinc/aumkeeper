package handlers

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"context"
)

// TaxGuide only forwards a fixed educational question. Reuse Guide's plan
// checks and budgets without adding business facts or tax data to prompts.
func TaxGuide(guide http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acct, ok := AccountFrom(r.Context())
		if !ok || acct.Role != domain.RoleOwner || acct.Workspace == nil {
			http.Error(w, "Owner access required", 403)
			return
		}
		var topic string
		switch r.PathValue("topic") {
		case "certification":
			topic = "the four IRS Form W-9 certification statements and when a signer should check an IRS notice"
		case "vendors":
			topic = "records to review with a tax professional before preparing 1099s from vendor W-9s and supplier payments"
		default:
			http.NotFound(w, r)
			return
		}
		data, _ := json.Marshal(map[string]string{"question": "Explain " + topic + " in plain English. Give general educational information only. Do not choose answers, request personal information, or claim a filing is required. Refer to IRS instructions."})
		req := r.Clone(r.Context())
		req.Body = io.NopCloser(bytes.NewReader(data))
		req.ContentLength = int64(len(data))
		req.Header.Set("Content-Type", "application/json")
		req.Form = nil
		req.PostForm = nil
		req.URL.RawQuery = ""
		guide.ServeHTTP(w, req)
	})
}

// TaxEducation removes Guide's default workspace description while retaining
// the request's accounting context for existing AI spend limits.
type TaxEducation struct{ GuideModel }

func (m TaxEducation) Guide(ctx context.Context, question string, draft bool) (string, error) {
	return m.GuideModel.Guide(assistant.WithWorkspaceContext(ctx, assistant.WorkspaceContext{}), question, draft)
}
