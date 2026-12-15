package handlers

import (
	"context"
	"log"
	"net/http"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

// Entitlements decides what a workspace may use (services.EntitlementService).
type Entitlements interface {
	For(ctx context.Context, ws domain.Workspace) (domain.Entitlement, error)
}

// RequireFeature lets a request through only when the signed-in workspace's
// entitlement includes f (#730). It runs on the server for every request,
// so hiding a button is never the only check. Use it inside RequireWorkspace.
// Refusals are JSON in the assistant's format, because the gated routes are
// called from scripts. It fails closed: no account, a store device, or an
// error reading the entitlement refuses the request.
func RequireFeature(ents Entitlements, f domain.Feature, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acct, ok := AccountFrom(r.Context())
		if !ok || acct.Workspace == nil || acct.IsStore() {
			writeAssistant(w, http.StatusForbidden, assistant.Result{Kind: assistant.KindDenied, Message: "Your account cannot do that here."})
			return
		}
		ent, err := ents.For(r.Context(), *acct.Workspace)
		if err != nil {
			log.Printf("❌ entitlement workspace=%d: %v", acct.Workspace.ID, err)
			writeAssistant(w, http.StatusServiceUnavailable, assistant.Result{Kind: assistant.KindError, Retry: true,
				Message: "We could not check your plan just now. Please try again."})
			return
		}
		if !ent.Allows(f) {
			writeAssistant(w, http.StatusPaymentRequired, assistant.Result{Kind: assistant.KindDenied,
				Message: featureNeedsPlan(f)})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WithEntitlement reads the signed-in workspace's entitlement once per
// request and puts it on the account in the context, so the pages it
// renders can offer only what the server will allow (#761). It is the same
// answer RequireFeature enforces; the page only shows it. It looks nothing
// up when drafting is off, for store devices or without a workspace. A
// failed lookup is logged and leaves the entitlement unset, so nothing
// paid is offered (fail closed). Use inside RequireWorkspace.
func WithEntitlement(ents Entitlements, offered func() bool, next http.Handler) http.Handler {
	if ents == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acct, ok := AccountFrom(r.Context())
		if ok && acct.Workspace != nil && !acct.IsStore() && offered() {
			ent, err := ents.For(r.Context(), *acct.Workspace)
			if err != nil {
				log.Printf("❌ entitlement workspace=%d: %v", acct.Workspace.ID, err)
			} else {
				acct.Entitlement = &ent
				r = r.WithContext(WithAccount(r.Context(), acct))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func featureNeedsPlan(f domain.Feature) string {
	switch f {
	case domain.FeatureAum:
		return "Aum is part of Intelligent. Your business stays on Free, and everything you do by hand keeps working. See Plans to upgrade."
	case domain.FeatureOnSite:
		return "This is part of Specialist. See Plans to upgrade."
	}
	return "This is part of Intelligent. Your business stays on Free, and everything you do by hand keeps working. See Plans to upgrade."
}
