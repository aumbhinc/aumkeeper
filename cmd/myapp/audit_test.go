package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

func TestAuditHistoryAttributesChangesAndProtectsWorkspace(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, url, "e2e_audit")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "audit-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "audit-other@example.test")
	other.Role = domain.RoleOwner
	ws, user := owner.Workspace.ID, owner.User.ID
	auth := handlers.WithAccount(ctx, owner)
	repos := repository.New(pool)
	store := repository.NewAuditStore(repos)
	staff := repository.NewStaffRepository(repos)
	st, err := staff.Create(auth, domain.Staff{WorkspaceID: ws, EmployeeCode: "A-1",
		FirstName: "Sample", LastName: "Worker", Email: "worker@example.test", Role: "Clerk",
		TaxFileStatus: "not_filed", Wage: 12, Status: "active", PaymentFrequency: "weekly"})
	if err != nil {
		t.Fatal(err)
	}
	st.Wage = 15
	if st, err = staff.Update(auth, st); err != nil {
		t.Fatal(err)
	}
	st.Comments = "notes must stay out of audit history"
	if _, err := staff.Update(auth, st); err != nil {
		t.Fatal(err)
	}
	// A later operation without a verified user must not inherit this one.
	st.Wage = 16
	if _, err := staff.Update(ctx, st); err != nil {
		t.Fatal(err)
	}

	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	product, err := repository.NewProductRepository(repos).Create(auth, domain.Product{
		WorkspaceID: ws, SKU: "AUDIT", Name: "Sample", Unit: "each", Price: 10, Cost: 4,
		StockQuantity: 5, Status: domain.ProductStatusActive,
	}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	sale, err := repository.NewOrderRepository(repos).CreateSale(auth, domain.Order{
		WorkspaceID: ws, WalkIn: true, Status: domain.OrderStatusOpen, OrderDate: day,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}},
	}, []domain.InvoicePayment{{Amount: 10, Method: domain.PayCash, Reference: "private receipt reference"}}, user, day)
	if err != nil {
		t.Fatal(err)
	}
	if sale.InvoiceID == 0 {
		t.Fatal("fixture sale did not create its invoice")
	}

	rv := domain.TaskReview{
		WorkspaceID: ws, StaffID: st.ID, ReviewerID: user, ReviewerName: "Owner",
		Completion: 4, Quality: 4, Timeliness: 4, Consistency: 4, Overall: 4,
		Comment: "private rating comment", ByManager: true,
	}
	ratings := repository.NewPerformanceRepository(repos)
	if _, err := ratings.SaveTeammateRating(auth, rv, day); err != nil {
		t.Fatal(err)
	}
	rv.Comment = "updated private rating comment"
	if _, err := ratings.SaveTeammateRating(auth, rv, day); err != nil {
		t.Fatal(err)
	}

	team := repository.NewTeamRepository(repos)
	hash := []byte("audit-test-invite")
	if _, err := team.CreateInvite(auth, domain.Invitation{WorkspaceID: ws, Email: "audit-joiner@example.test",
		Role: domain.RoleMember, ExpiresAt: time.Now().Add(time.Hour)}, user, hash); err != nil {
		t.Fatal(err)
	}
	memberID, err := team.AcceptInvite(ctx, hash, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	billing := repository.NewSubscriptionRepository(repos)
	if err := billing.SetStripeCustomer(auth, ws, "cus_private-audit"); err != nil {
		t.Fatal(err)
	}
	stripe := domain.WithAuditActor(ctx, domain.AuditActor{Source: "stripe"})
	if err := billing.ProcessStripeEvent(stripe, "evt_audit_test", "customer.subscription.updated", "sub_private-audit", func(store repository.StripeEventStore) error {
		workspaceID, sub, err := store.LockCustomer(stripe, "cus_private-audit")
		if err != nil {
			return err
		}
		sub.Status, sub.Plan, sub.StripeSubscriptionID = domain.SubActive, domain.PlanStandard, "sub_private-audit"
		sub.Rate = domain.BillingRate{Interval: domain.BillingMonth, UnitCents: 6900}
		return store.SaveSubscription(stripe, workspaceID, sub)
	}); err != nil {
		t.Fatal(err)
	}
	// Verify rollback removes the audit row along with the attempted write.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "UPDATE staff SET wage = 17 WHERE id = $1", st.ID); err != nil {
		tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	events, err := store.List(ctx, ws, user, 0)
	if err != nil {
		t.Fatal(err)
	}
	requireEvent := func(subject, action, actor, field string) {
		t.Helper()
		for _, e := range events {
			if e.Subject == subject && e.Action == action && e.Actor == actor && slices.Contains(e.Fields, field) {
				return
			}
		}
		t.Errorf("missing %s %s by %s for %s: %+v", subject, action, actor, field, events)
	}
	requireEvent("wages", "update", owner.User.Email, "wage")
	requireEvent("wages", "update", "System", "wage")
	requireEvent("invoice", "insert", owner.User.Email, "amount")
	requireEvent("invoice payment", "insert", owner.User.Email, "method")
	requireEvent("rating", "update", owner.User.Email, "comment")
	requireEvent("role invitation", "insert", owner.User.Email, "role")
	requireEvent("role", "insert", "audit-joiner@example.test", "role")
	requireEvent("billing subscription", "update", "Stripe", "status")
	var wageUpdates int
	for _, e := range events {
		if e.Subject == "wages" && e.Action == "update" {
			wageUpdates++
		}
	}
	if wageUpdates != 2 {
		t.Fatalf("untracked field or rolled-back write added history: %d wage updates", wageUpdates)
	}

	h := handlers.NewAuditHandler(render.NewRenderer(loadTemplates(t), false), store, time.UTC)
	view := func(account domain.Account, path string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		asAccount(account, h).ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		return res
	}
	result := view(owner, "/data/audit")
	body := result.Body.String()
	if result.Code != http.StatusOK || !strings.Contains(body, "Changed wages") || !strings.Contains(body, owner.User.Email) ||
		!strings.Contains(result.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("owner history returned %d", result.Code)
	}
	for _, secret := range []string{"private rating comment", "private receipt reference", "cus_private-audit", "sub_private-audit", "notes must stay out"} {
		if strings.Contains(body, secret) {
			t.Errorf("audit page exposes %q", secret)
		}
	}
	admin := owner
	admin.Role = domain.RoleAdmin
	if result := view(admin, "/data/audit"); result.Code != http.StatusForbidden {
		t.Fatalf("admin status %d", result.Code)
	}
	for _, id := range []int{memberID, other.User.ID} {
		rows, err := store.List(ctx, ws, id, 0)
		if err != nil || len(rows) != 0 {
			t.Fatalf("non-owner history: %+v, %v", rows, err)
		}
	}
	if _, err := pool.Exec(ctx, "UPDATE audit_events SET actor_label = 'Changed' WHERE workspace_id = $1", ws); err == nil {
		t.Fatal("audit records could be modified")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM audit_events WHERE workspace_id = $1", ws); err == nil {
		t.Fatal("audit records could be deleted")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO audit_events (workspace_id,recorded_at,actor_label,subject,subject_id,action,fields)
		VALUES ($1,NOW()-interval '366 days','System','wages',1,'insert',ARRAY['wage'])`, ws); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < repository.AuditPageSize; i++ {
		st.Wage++
		if _, err := staff.Update(auth, st); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.List(ctx, ws, user, 0)
	if err != nil || len(first) != repository.AuditPageSize+1 || !strings.Contains(view(owner, "/data/audit").Body.String(), "Older changes") {
		t.Fatalf("pagination first page: %d, %v", len(first), err)
	}
	older, err := store.List(ctx, ws, user, first[repository.AuditPageSize-1].ID)
	if err != nil || !slices.ContainsFunc(older, func(e domain.AuditEvent) bool {
		return e.RecordedAt.Before(time.Now().AddDate(-1, 0, 0))
	}) {
		t.Fatalf("older history missing: %+v, %v", older, err)
	}
	if err := repository.DeleteWorkspace(ctx, repos, ws, owner.User.Email); !errors.Is(err, repository.ErrPlanActive) {
		t.Fatalf("active subscription deletion: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE subscriptions SET status = 'canceled' WHERE workspace_id = $1", ws); err != nil {
		t.Fatal(err)
	}
	if err := repository.DeleteWorkspace(ctx, repos, ws, owner.User.Email); err != nil {
		t.Fatalf("authorized workspace deletion: %v", err)
	}
	var retained int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM audit_events WHERE workspace_id = $1", ws).Scan(&retained); err != nil || retained != 0 {
		t.Fatalf("deleted workspace still has audit records: %d, %v", retained, err)
	}
}
