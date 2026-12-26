package aum

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// fakeProducts returns one catalog per workspace and records who asked.
type fakeProducts struct {
	byWS  map[int][]domain.Product
	asked []int
	err   error
}

func (f *fakeProducts) ListProducts(_ context.Context, ws int) ([]domain.Product, error) {
	f.asked = append(f.asked, ws)
	return f.byWS[ws], f.err
}

func product(ws, id int, name string, stock, level int, cost float64, status string) domain.Product {
	return domain.Product{ID: id, WorkspaceID: ws, SKU: "S" + name, Name: name, Unit: "each",
		StockQuantity: stock, ReorderLevel: level, Cost: cost, Status: status}
}

func reorderTool(t *testing.T, p ProductLister) Tool {
	t.Helper()
	r, err := NewRegistry(StockTools(p)...)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Names(), ","); got != ToolReorderList {
		t.Fatalf("stock tools = %s", got)
	}
	tool, _ := r.Lookup(ToolReorderList)
	return tool
}

func runReorder(t *testing.T, tool Tool, a Actor, input string) ReorderListOutput {
	t.Helper()
	raw, err := tool.Run(context.Background(), a, json.RawMessage(input))
	if err != nil {
		t.Fatalf("run %s: %v", input, err)
	}
	var out ReorderListOutput
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("output %s: %v", raw, err)
	}
	return out
}

// reorder_list only reads, cannot be granted to a specialist, and admits
// only the business's own members.
func TestReorderListIsReadOnlyAndMembersOnly(t *testing.T) {
	tool := reorderTool(t, &fakeProducts{})
	if tool.Tier != TierRead || !tool.Rerunnable || tool.Specialists || tool.Verify != nil {
		t.Errorf("tool = tier %s, rerunnable %v, specialists %v", tool.Tier, tool.Rerunnable, tool.Specialists)
	}
	ctx := context.Background()
	for _, role := range []string{domain.RoleOwner, domain.RoleAdmin, domain.RoleMember} {
		if err := tool.Authorize(ctx, Actor{WorkspaceID: 1, UserID: 1, Role: role}); err != nil {
			t.Errorf("role %s refused: %v", role, err)
		}
	}
	for _, role := range []string{"", "store", "platform_admin", "viewer", RoleSpecialist} {
		a := Actor{WorkspaceID: 1, UserID: 1, Role: role}
		if tool.Authorize(ctx, a) == nil {
			t.Errorf("Authorize allows role %q", role)
		}
		// Run refuses too, without reading anything.
		p := &fakeProducts{byWS: map[int][]domain.Product{1: {product(1, 1, "Tea", 0, 5, 1, domain.ProductStatusActive)}}}
		if out, err := reorderTool(t, p).Run(ctx, a, json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) || out != nil || len(p.asked) != 0 {
			t.Errorf("Run as %q: %s, %v, asked %v", role, out, err, p.asked)
		}
	}
}

// The list follows the Products page: active products that are out of
// stock or at or below their reorder level, and nothing else.
func TestReorderListRule(t *testing.T) {
	active := domain.ProductStatusActive
	p := &fakeProducts{byWS: map[int][]domain.Product{
		7: {
			product(7, 1, "At level", 5, 5, 2.00, active),
			product(7, 2, "Below", 2, 10, 1.26, active),
			product(7, 3, "Empty no level", 0, 0, 0, active),
			product(7, 4, "Empty with level", 0, 4, 3, active),
			product(7, 5, "Fine", 9, 3, 1, active),
			product(7, 6, "No level", 12, 0, 1, active),
			product(7, 7, "Paused and low", 0, 5, 1, domain.ProductStatusInactive),
			product(7, 8, "Draft and low", 1, 5, 1, domain.ProductStatusDraft),
			product(7, 9, "Archived", 0, 5, 1, domain.ProductStatusArchived),
			// A row from another business must never be reported, even
			// if a service were to return one.
			product(8, 10, "Someone else's", 0, 5, 1, active),
		},
		8: {product(8, 10, "Someone else's", 0, 5, 9.99, active)},
	}}
	tool := reorderTool(t, p)
	owner := Actor{WorkspaceID: 7, UserID: 1, Role: domain.RoleOwner}

	out := runReorder(t, tool, owner, `{}`)
	var names []string
	for _, l := range out.Products {
		names = append(names, l.Name)
	}
	// Out of stock first, then furthest below the level; ties keep the
	// catalog's order.
	if got, want := strings.Join(names, "|"), "Empty with level|Empty no level|Below|At level"; got != want {
		t.Fatalf("products = %s, want %s", got, want)
	}
	if out.Total != 4 || out.Truncated || out.NoReorderLevel != 2 || !strings.Contains(out.Message, "nothing was ordered") {
		t.Errorf("out = %+v", out)
	}
	if len(p.asked) != 1 || p.asked[0] != 7 {
		t.Errorf("catalogs read: %v, want only workspace 7", p.asked)
	}
	below := out.Products[2]
	if below.ProductID != 2 || below.OnHand != 2 || below.ReorderLevel != 10 || below.BelowLevelBy != 8 || below.OutOfStock ||
		below.UnitCostCents == nil || *below.UnitCostCents != 126 {
		t.Errorf("below = %+v", below)
	}
	if l := out.Products[0]; !l.OutOfStock || l.BelowLevelBy != 4 || l.UnitCostCents == nil || *l.UnitCostCents != 300 {
		t.Errorf("empty with level = %+v", l)
	}
	if l := out.Products[1]; !l.OutOfStock || l.BelowLevelBy != 0 || l.UnitCostCents != nil {
		t.Errorf("empty, no level, no cost = %+v", l)
	}
	if l := out.Products[3]; l.OutOfStock || l.BelowLevelBy != 0 {
		t.Errorf("at level = %+v", l)
	}

	// A member gets the same list without costs.
	member := Actor{WorkspaceID: 7, UserID: 2, Role: domain.RoleMember}
	raw, err := tool.Run(context.Background(), member, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "cost") {
		t.Errorf("member output shows a cost: %s", raw)
	}
	if m := runReorder(t, tool, member, `{}`); m.Total != 4 {
		t.Errorf("member total = %d", m.Total)
	}

	// The limit shortens the list and says so; the total stays whole.
	if cut := runReorder(t, tool, owner, `{"limit":2}`); len(cut.Products) != 2 || cut.Total != 4 || !cut.Truncated || cut.Products[1].Name != "Empty no level" {
		t.Errorf("limit 2 = %+v", cut)
	}

	// The other business sees only its own product.
	other := runReorder(t, tool, Actor{WorkspaceID: 8, UserID: 9, Role: domain.RoleAdmin}, `{}`)
	if other.Total != 1 || other.Products[0].ProductID != 10 || *other.Products[0].UnitCostCents != 999 {
		t.Errorf("other business = %+v", other)
	}
}

func TestReorderListEmptyAndErrors(t *testing.T) {
	active := domain.ProductStatusActive
	owner := Actor{WorkspaceID: 3, UserID: 1, Role: domain.RoleOwner}

	// Nothing low: an empty array, not null, and a note when levels are
	// missing so silence is not read as "all fine".
	p := &fakeProducts{byWS: map[int][]domain.Product{3: {product(3, 1, "Fine", 9, 3, 1, active), product(3, 2, "No level", 4, 0, 1, active)}}}
	tool := reorderTool(t, p)
	raw, err := tool.Run(context.Background(), owner, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(raw), `"products":[]`) {
		t.Fatalf("empty list = %s, %v", raw, err)
	}
	if out := runReorder(t, tool, owner, `{}`); out.Total != 0 || out.NoReorderLevel != 1 || !strings.Contains(out.Message, "no reorder level") {
		t.Errorf("out = %+v", out)
	}
	if out := runReorder(t, reorderTool(t, &fakeProducts{}), owner, `{}`); out.Total != 0 || out.NoReorderLevel != 0 || strings.Contains(out.Message, "no reorder level") {
		t.Errorf("empty catalog = %+v", out)
	}
	// A dish is cooked when it's ordered: no reorder level is missing (#1158).
	dish := product(3, 3, "Fried chicken", 0, 0, 9, active)
	dish.MadeToOrder = true
	if out := runReorder(t, reorderTool(t, &fakeProducts{byWS: map[int][]domain.Product{3: {dish}}}), owner, `{}`); out.Total != 0 || out.NoReorderLevel != 0 {
		t.Errorf("a dish = %+v", out)
	}

	// Strict input: unknown fields, a workspace named by the caller, bad limits.
	for _, in := range []string{`{"workspace_id":8}`, `{"limit":-1}`, `{"limit":201}`, `{"limit":"all"}`, `{"product":"Tea"}`, `{} {}`, `[]`} {
		before := len(p.asked)
		_, err := tool.Run(context.Background(), owner, json.RawMessage(in))
		var fail *Failure
		if !errors.As(err, &fail) || fail.Retryable || len(p.asked) != before {
			t.Errorf("input %s: %v (catalog read: %v)", in, err, len(p.asked) != before)
		}
	}

	// A service error is not turned into an answer.
	boom := errors.New("database down")
	if out, err := reorderTool(t, &fakeProducts{err: boom}).Run(context.Background(), owner, json.RawMessage(`{}`)); !errors.Is(err, boom) || out != nil {
		t.Errorf("service error: %s, %v", out, err)
	}
}

func TestCostCents(t *testing.T) {
	for cost, want := range map[float64]int64{1.20: 120, 0.07: 7, 19.999: 2000, 1234567.89: 123456789} {
		if got := costCents(cost); got == nil || *got != want {
			t.Errorf("costCents(%v) = %v, want %d", cost, got, want)
		}
	}
	for _, cost := range []float64{0, -1, 0.004, math.NaN(), math.Inf(1), 1e300} {
		if got := costCents(cost); got != nil {
			t.Errorf("costCents(%v) = %d, want none", cost, *got)
		}
	}
}
