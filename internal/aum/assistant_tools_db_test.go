package aum

// supplier_invoice, gross_profit and product_photo through the executor
// against a real database (#961): the member is rechecked on every run,
// a replay returns the stored result, a reused key is refused, and another
// business cannot read the record. Skipped without TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// countingCatalog counts catalog reads, so a replay is seen not to run.
type countingCatalog struct {
	inner ProductLister
	n     int
}

func (c *countingCatalog) ListProducts(ctx context.Context, ws int) ([]domain.Product, error) {
	c.n++
	return c.inner.ListProducts(ctx, ws)
}

// fakeProfits answers with a figure that names the workspace asked about.
type fakeProfits struct{ n int }

func (p *fakeProfits) Profit(_ context.Context, ws int, _, _ time.Time) (repository.ProfitSnapshot, error) {
	p.n++
	return repository.ProfitSnapshot{RevenueCents: int64(ws) * 1000, KnownCostCents: 100, TotalOrders: 3}, nil
}

// fakePhotos stands in for the model.
type fakePhotos struct{ invoice, product int }

func (p *fakePhotos) InvoicePhoto(_ context.Context, _ assistant.Business, img domain.ProductImage) (assistant.InvoicePhotoDraft, error) {
	p.invoice++
	return assistant.InvoicePhotoDraft{Supplier: fmt.Sprintf("Supplier for workspace %d", img.WorkspaceID),
		Lines: []assistant.InvoicePhotoLine{}, Uncertain: []string{}, Problems: []string{}}, nil
}

func (p *fakePhotos) ProductPhoto(_ context.Context, _ assistant.Business, img domain.ProductImage) (map[string]string, error) {
	p.product++
	return map[string]string{"name": "Green tea 20 bags", "brand": fmt.Sprintf("Acme %d", img.WorkspaceID), "price": "4.50"}, nil
}

func (f *fixture) addAdmin(t *testing.T, s shop, email string) Actor {
	t.Helper()
	u, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, s.ws, u.ID); err != nil {
		t.Fatal(err)
	}
	return Actor{WorkspaceID: s.ws, UserID: u.ID, Role: domain.RoleAdmin}
}

func TestAssistantToolsThroughExecutor(t *testing.T) {
	f := newFixture(t, "aum_assistant_tools")
	ctx := context.Background()
	repos := repository.New(f.pool)
	catalog := &countingCatalog{inner: services.NewProductService(repository.NewProductRepository(repos))}
	profits, photos := &fakeProfits{}, &fakePhotos{}
	router := &assistant.Router{Catalog: catalog, Profits: profits}
	ex := f.executor(t, AssistantTools(router, photos)...)

	imgA := domain.ProductImage{ContentType: "image/png", Data: []byte("photo-a")}
	imgB := domain.ProductImage{ContentType: "image/png", Data: []byte("photo-b")}
	invoice := func(desc string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"supplier":"Acme","lines":[{"description":%q,"quantity":2,"unit_cost_cents":150,"units_per_case":0}]}`, desc))
	}

	cases := []struct {
		name, tool string
		first      json.RawMessage
		second     json.RawMessage // a different request
		ctx        context.Context
		runs       func() int
	}{
		{"supplier invoice", ToolSupplierInvoice, invoice("Green tea"), invoice("Black tea"), ctx, func() int { return catalog.n }},
		{"supplier invoice photo", ToolSupplierInvoice, ImageInput(imgA), ImageInput(imgB), WithImage(ctx, imgA), func() int { return photos.invoice }},
		{"gross profit", ToolGrossProfit, json.RawMessage(`{"period":"today"}`), json.RawMessage(`{"period":"this_month"}`), ctx, func() int { return profits.n }},
		{"product photo", ToolProductPhoto, ImageInput(imgA), ImageInput(imgB), WithImage(ctx, imgA), func() int { return photos.product }},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			admin := f.addAdmin(t, f.a, fmt.Sprintf("admin%d@shop-a.example", i))
			key := fmt.Sprintf("%s-key-%d", c.tool, i)

			res, err := ex.Execute(c.ctx, admin, c.tool, key, c.first)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != StatusSucceeded || !res.Verified || res.Replayed || res.Attempts != 1 {
				t.Fatalf("result = %+v", res)
			}
			if got := f.events(t, f.a.ws, res.ExecutionID); got != "started,succeeded" {
				t.Errorf("events = %s", got)
			}
			ran := c.runs()
			if ran != 1 {
				t.Errorf("tool ran %d times, want 1", ran)
			}

			// A replay returns the stored result and does not run again.
			again, err := ex.Execute(c.ctx, admin, c.tool, key, c.first)
			if err != nil {
				t.Fatal(err)
			}
			if !again.Replayed || again.ExecutionID != res.ExecutionID || string(again.Output) != string(res.Output) {
				t.Errorf("replay = %+v", again)
			}
			if c.runs() != ran {
				t.Errorf("replay ran the tool again")
			}

			// The key is for this request only, and for the person who made it.
			if _, err := ex.Execute(c.ctx, admin, c.tool, key, c.second); !errors.Is(err, ErrKeyReused) {
				t.Errorf("same key, other input: %v", err)
			}
			if _, err := ex.Execute(c.ctx, f.a.asOwner(), c.tool, key, c.first); !errors.Is(err, ErrKeyReused) {
				t.Errorf("same key, other person: %v", err)
			}

			// What is stored is small: never a picture.
			if n := f.count(t, `SELECT length(input::text) FROM aum_executions WHERE workspace_id = $1 AND id = $2`, f.a.ws, res.ExecutionID); n > 1024 {
				t.Errorf("stored input is %d bytes", n)
			}

			// Business B cannot read A's record, and its own run under the
			// same key is its own record in B.
			if st, err := ex.Status(ctx, f.b.asOwner(), key); !errors.Is(err, ErrNotFound) || len(st.Output) != 0 {
				t.Errorf("B reading A's execution: %+v %v", st, err)
			}
			bRes, err := ex.Execute(c.ctx, f.b.asOwner(), c.tool, key, c.first)
			if err != nil {
				t.Fatal(err)
			}
			if bRes.ExecutionID == res.ExecutionID || bRes.Replayed || string(bRes.Output) == string(res.Output) {
				t.Errorf("B's run = %+v, A's = %+v", bRes, res)
			}
			// B's own record is invisible to A in turn.
			if _, err := ex.Status(ctx, f.a.asOwner(), key); err != nil {
				t.Errorf("A's owner reading A's execution: %v", err)
			}

			// A removed member is refused at once, on a new request and on
			// a replay, even with the old session.
			if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, admin.UserID); err != nil {
				t.Fatal(err)
			}
			if _, err := ex.Execute(c.ctx, admin, c.tool, key+"-new", c.first); !errors.Is(err, ErrDenied) {
				t.Errorf("removed member, new request: %v", err)
			}
			if _, err := ex.Execute(c.ctx, admin, c.tool, key, c.first); !errors.Is(err, ErrDenied) {
				t.Errorf("removed member, replay: %v", err)
			}
		})
	}

	t.Run("the actor's workspace is used, never the input's", func(t *testing.T) {
		// A workspace in the input is not a declared field: it is refused
		// before anything is stored or run (#909).
		in := json.RawMessage(fmt.Sprintf(`{"period":"today","workspace_id":%d}`, f.b.ws))
		if res, err := ex.Execute(ctx, f.a.asOwner(), ToolGrossProfit, "profit-ws-0001", in); !errors.Is(err, ErrBadInput) {
			t.Errorf("workspace in input: %+v, %v", res, err)
		}
		ok, err := ex.Execute(ctx, f.a.asOwner(), ToolGrossProfit, "profit-ws-0002", json.RawMessage(`{"period":"today"}`))
		if err != nil {
			t.Fatal(err)
		}
		var out CommandToolOutput
		if err := json.Unmarshal(ok.Output, &out); err != nil || out.Result == nil || out.Result.Profit == nil ||
			out.Result.Profit.NetSales != int64(f.a.ws)*1000 {
			t.Errorf("profit is not A's: %s (%v)", ok.Output, err)
		}
	})

	t.Run("roles", func(t *testing.T) {
		for _, tool := range []string{ToolSupplierInvoice, ToolGrossProfit} {
			in := json.RawMessage(`{"period":"today"}`)
			if tool == ToolSupplierInvoice {
				in = invoice("Green tea")
			}
			// Costs are for owners and admins, whatever the session says.
			pretend := Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleOwner}
			if _, err := ex.Execute(ctx, pretend, tool, tool+"-member-01", in); !errors.Is(err, ErrDenied) {
				t.Errorf("%s as a member: %v", tool, err)
			}
		}
		// A member may draft a product from a photo.
		res, err := ex.Execute(WithImage(ctx, imgA), f.a.asMember(), ToolProductPhoto, "photo-member-01", ImageInput(imgA))
		if err != nil || res.Status != StatusSucceeded {
			t.Errorf("member product photo: %+v %v", res, err)
		}
		// Someone who is not a member of A is refused.
		outsider := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
		if _, err := ex.Execute(WithImage(ctx, imgA), outsider, ToolProductPhoto, "photo-outsider-01", ImageInput(imgA)); !errors.Is(err, ErrDenied) {
			t.Errorf("B's owner in A: %v", err)
		}
		// None can be granted to a specialist yet.
		spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "specialist@assistant-tools.example")
		if err != nil {
			t.Fatal(err)
		}
		clock := time.Now().Truncate(time.Second)
		ex.Now = func() time.Time { return clock }
		for _, tool := range []string{ToolSupplierInvoice, ToolGrossProfit, ToolProductPhoto} {
			g := Grant{SpecialistID: spec.ID, Tools: []string{tool}, Consent: "Help with this.", ExpiresAt: clock.Add(24 * time.Hour)}
			if _, err := ex.GrantAccess(ctx, f.a.asOwner(), g); !errors.Is(err, ErrBadGrant) {
				t.Errorf("granting %s: %v", tool, err)
			}
		}
	})

	t.Run("a photo must come with its own request", func(t *testing.T) {
		before := photos.product
		// No photo in the request: nothing is read.
		res, err := ex.Execute(ctx, f.a.asOwner(), ToolProductPhoto, "photo-none-0001", ImageInput(imgA))
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusFailed || res.Retryable || photos.product != before {
			t.Errorf("no photo: %+v", res)
		}
		// A different photo than the one the input names is not read.
		res, err = ex.Execute(WithImage(ctx, imgB), f.a.asOwner(), ToolProductPhoto, "photo-swap-0001", ImageInput(imgA))
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusFailed || photos.product != before {
			t.Errorf("swapped photo: %+v", res)
		}
	})

	t.Run("a draft that is not a product record is not reported as done", func(t *testing.T) {
		tool, _ := ex.Tools.Lookup(ToolProductPhoto)
		for _, bad := range []string{`null`, `{"unknown":"x"}`, `{"price":"free"}`} {
			if err := tool.Verify(ctx, f.a.asOwner(), json.RawMessage(bad)); err == nil {
				t.Errorf("verified %s", bad)
			}
		}
		if err := tool.Verify(ctx, f.a.asOwner(), json.RawMessage(`{"name":"Green tea","price":"4.50"}`)); err != nil {
			t.Errorf("good draft: %v", err)
		}
	})
}

func TestAssistantToolsRegistered(t *testing.T) {
	r, err := NewRegistry(AssistantTools(nil, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Names(), ","); got != "gross_profit,product_photo,supplier_invoice" {
		t.Fatalf("tools = %s", got)
	}
	want := map[string]string{ToolSupplierInvoice: TierRead, ToolGrossProfit: TierRead, ToolProductPhoto: TierDraft}
	for name, tier := range want {
		tool, _ := r.Lookup(name)
		if tool.Tier != tier || tool.Specialists {
			t.Errorf("%s: tier %s, specialists %v", name, tool.Tier, tool.Specialists)
		}
		if (tier == TierDraft) != (tool.Verify != nil) {
			t.Errorf("%s: verify = %v", name, tool.Verify != nil)
		}
		for _, role := range []string{"", "store", "platform_admin", "viewer", RoleSpecialist} {
			if tool.Authorize(context.Background(), Actor{WorkspaceID: 1, UserID: 1, Role: role}) == nil {
				t.Errorf("%s allows role %q", name, role)
			}
		}
	}
}
