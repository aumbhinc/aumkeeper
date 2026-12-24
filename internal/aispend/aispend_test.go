package aispend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
)

func TestPrices(t *testing.T) {
	p, err := ParsePrices("claude-haiku*=100:500, claude-opus-5-5=500:2500,claude-*=300:1500")
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]Price{
		"claude-opus-5-5":   {500, 2500},
		"claude-haiku-5-5":  {100, 500},
		"claude-sonnet-5-5": {300, 1500},
		"gpt-x":             FallbackPrice,
	} {
		if got := p.For(model); got != want {
			t.Errorf("%s: %+v, want %+v", model, got, want)
		}
	}
	// 1,000 input tokens at 300c/MTok = 0.3 cents = 300 millicents;
	// 1 output token at 1500c/MTok = 1.5 millicents, rounded up.
	if got := (Price{300, 1500}).Millicents(1000, 1); got != 302 {
		t.Errorf("millicents %d", got)
	}
	for _, bad := range []string{"x", "a=1", "a=1:b", "=1:2", "a=-1:2"} {
		if _, err := ParsePrices(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	c, err := ConfigFromEnv(get)
	if err != nil || c.Disabled || c.PlanMonthlyCents[domain.TierIntelligent] != DefaultIntelligentMonthlyCent ||
		c.PlatformDailyCents != DefaultPlatformDailyCents || c.PublicDailyCents != DefaultPublicDailyCents {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	env = map[string]string{"AI_SPEND_KILL": "1", "AI_INTELLIGENT_MONTHLY_CAP_CENTS": "2500", "AI_FREE_MONTHLY_CAP_CENTS": "0",
		"AI_PLATFORM_DAILY_CAP_CENTS": "100000", "AI_PRICES": "m=1:2"}
	c, err = ConfigFromEnv(get)
	if err != nil || !c.Disabled || c.PlanMonthlyCents[domain.TierIntelligent] != 2500 || c.PlanMonthlyCents[domain.TierFree] != 0 ||
		c.PlanMonthlyCents[domain.TierSpecialist] != DefaultSpecialistMonthlyCents || c.PlatformDailyCents != 100000 || c.Prices["m"] != (Price{1, 2}) {
		t.Errorf("overrides: %+v %v", c, err)
	}
	for _, bad := range []map[string]string{{"AI_PUBLIC_DAILY_CAP_CENTS": "lots"}, {"AI_SPECIALIST_MONTHLY_CAP_CENTS": "-5"}, {"AI_PRICES": "m=1"}} {
		env = bad
		if _, err := ConfigFromEnv(get); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestEstimateCountsImagesNotTheirBytes(t *testing.T) {
	g := &Guard{Config: Config{Prices: Prices{"m": {InCentsPerMTok: 1000, OutCentsPerMTok: 1000}}}}
	img := strings.Repeat("A", 3_000_000)
	body := fmt.Sprintf(`{"model":"m","max_tokens":100,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"%s"}},{"type":"text","text":"hi"}]}]}`, img)
	model, est := g.estimate([]byte(body))
	// The text is about 200 bytes, so about 67 tokens, plus 4,784 for the
	// image (the most one costs, #1473) and 100 out: about 4,951 tokens at
	// 1000c/MTok, about 4,951 millicents. A 3 MB image counted as text would
	// be 1,000,000 tokens.
	if model != "m" || est < 4884 || est > 5100 {
		t.Errorf("estimate %q %d", model, est)
	}
	// A PDF can hold many pages, so more is set aside for it.
	pdf := strings.NewReplacer("image/jpeg", "application/pdf", `"type":"image"`, `"type":"document"`).Replace(body)
	if _, est := g.estimate([]byte(pdf)); est < 125_000 || est > 127_000 {
		t.Errorf("PDF estimate %d", est)
	}
}

// spendPool gives the test its own schema with every migration and one
// business.
func spendPool(t *testing.T, schema string) (*pgxpool.Pool, []domain.Workspace) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if c, err := pgxpool.New(context.Background(), url); err == nil {
			c.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			c.Close()
		}
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var wss []domain.Workspace
	for _, name := range []string{"Tea Shop", "Other Shop"} {
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		wss = append(wss, domain.Workspace{ID: id, Name: name})
	}
	return pool, wss
}

// guardFor has an intelligent business capped at 10 cents a month, the
// website helper at 2 cents a day and the platform at 50 cents a day.
func guardFor(pool *pgxpool.Pool) *Guard {
	return &Guard{Pool: pool,
		Config: Config{PlatformDailyCents: 50, PublicDailyCents: 2,
			PlanMonthlyCents: map[domain.Tier]int64{domain.TierIntelligent: 10, domain.TierFree: 0}},
		Tier: func(_ context.Context, ws domain.Workspace) (domain.Tier, error) {
			if ws.Name == "Other Shop" {
				return domain.TierFree, nil
			}
			return domain.TierIntelligent, nil
		}}
}

func TestReserveSettleRelease(t *testing.T) {
	pool, wss := spendPool(t, "aispend_caps")
	g := guardFor(pool)
	ctx := WithFeature(WithWorkspace(context.Background(), wss[0]), "planner")

	// 10 cents = 10,000 millicents. 6,000 fits; another 6,000 does not.
	a, err := g.Reserve(ctx, "", "m", 6000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Reserve(ctx, "", "m", 6000); !isBusiness(err) {
		t.Errorf("over the cap: %v", err)
	}
	// Settling at the real cost frees the difference.
	if err := g.Settle(ctx, a, "m", 1000, 1000); err != nil { // fallback price: 1.5c + 7.5c = 9,000 millicents
		t.Fatal(err)
	}
	if _, err := g.Reserve(ctx, "", "m", 1001); !isBusiness(err) {
		t.Errorf("9,000 + 1,001 passed a 10,000 cap: %v", err)
	}
	b, err := g.Reserve(ctx, "", "m", 1000)
	if err != nil {
		t.Errorf("exactly at the cap: %v", err)
	}
	if err := g.Release(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Reserve(ctx, "", "m", 1000); err != nil {
		t.Errorf("a released reservation still counts: %v", err)
	}
	var feature string
	var cost int64
	if err := pool.QueryRow(ctx, `SELECT feature, cost_millicents FROM ai_spend_events WHERE id = $1`, a).Scan(&feature, &cost); err != nil ||
		feature != "planner" || cost != 9000 {
		t.Errorf("settled row: %q %d %v", feature, cost, err)
	}

	// The other business (Free, cap 0) is refused, and A's spending is not
	// its business.
	if _, err := g.Reserve(WithWorkspace(context.Background(), wss[1]), "", "m", 1); !isBusiness(err) {
		t.Errorf("free plan: %v", err)
	}
	// The owner can lower the cap, never raise it above the plan's.
	if _, err := pool.Exec(ctx, `INSERT INTO ai_spend_limits (workspace_id, monthly_cap_cents) VALUES ($1, 1000)`, wss[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Reserve(ctx, "", "m", 1); !isBusiness(err) {
		t.Errorf("an owner cap of $10 raised a 10-cent plan cap: %v", err)
	}

	// The website helper has its own daily bucket (2 cents).
	pub := context.Background()
	if _, err := g.Reserve(pub, "", "m", 2000); err != nil {
		t.Errorf("public: %v", err)
	}
	if _, err := g.Reserve(pub, "", "m", 1); err == nil || !strings.Contains(err.Error(), "website helper") {
		t.Errorf("public over its cap: %v", err)
	}

	// A plan lookup failure refuses rather than spends.
	g.Tier = func(context.Context, domain.Workspace) (domain.Tier, error) { return "", errors.New("db") }
	if _, err := g.Reserve(ctx, "", "m", 1); err == nil {
		t.Error("an unknown plan was allowed to spend")
	}
	// The platform stop and the platform daily cap.
	g = guardFor(pool)
	g.Config.Disabled = true
	if le, ok := IsLimit(func() error { _, err := g.Reserve(pub, "", "m", 1); return err }()); !ok || !le.Platform {
		t.Errorf("kill switch: %v", le)
	}
	g = guardFor(pool)
	g.Config.PlatformDailyCents = 0
	if le, ok := IsLimit(func() error { _, err := g.Reserve(ctx, "", "m", 1); return err }()); !ok || !le.Platform {
		t.Errorf("platform cap: %v", le)
	}
}

func isBusiness(err error) bool {
	le, ok := IsLimit(err)
	return ok && !le.Platform && strings.Contains(le.Message, "this month")
}

// Concurrent requests queue for the cap check: with room for exactly five,
// exactly five of forty get through.
func TestReserveConcurrentCannotOvershoot(t *testing.T) {
	pool, wss := spendPool(t, "aispend_race")
	g := guardFor(pool)
	ctx := WithWorkspace(context.Background(), wss[0])
	var ok, refused atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := g.Reserve(ctx, "", "m", 2000)
			switch {
			case err == nil:
				ok.Add(1)
			case isBusiness(err):
				refused.Add(1)
			default:
				t.Errorf("reserve: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 5 || refused.Load() != 35 {
		t.Errorf("%d reserved, %d refused; want 5 and 35", ok.Load(), refused.Load())
	}
	var total int64
	if err := pool.QueryRow(ctx, `SELECT SUM(reserved_millicents) FROM ai_spend_events WHERE workspace_id = $1`, wss[0].ID).Scan(&total); err != nil || total != 10000 {
		t.Errorf("reserved %d, want exactly the 10,000 cap (%v)", total, err)
	}
}

// Through the real SDK client: a call is reserved, sent, and settled at
// the tokens the provider reports; a refused call never reaches the
// provider; a failed call is released.
func TestMiddlewareMetersRealClientCalls(t *testing.T) {
	pool, wss := spendPool(t, "aispend_client")
	g := guardFor(pool)
	g.Config.Prices = Prices{"claude-test": {InCentsPerMTok: 100, OutCentsPerMTok: 500}}
	var calls atomic.Int64
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test",
			"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,
			"usage":{"input_tokens":2000,"output_tokens":400,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`)
	}))
	defer srv.Close()
	client := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0), g.Option())
	ask := func(ctx context.Context, maxTokens int64) error {
		_, err := client.Messages.New(ctx, anthropic.MessageNewParams{
			Model: "claude-test", MaxTokens: maxTokens,
			Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hello"))},
		})
		return err
	}
	ctx := WithFeature(WithWorkspace(context.Background(), wss[0]), "command")
	if err := ask(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	var st string
	var in, out, cost int64
	if err := pool.QueryRow(ctx, `SELECT status, input_tokens, output_tokens, cost_millicents FROM ai_spend_events ORDER BY id DESC LIMIT 1`).
		Scan(&st, &in, &out, &cost); err != nil {
		t.Fatal(err)
	}
	// 2,000 in at 100c/MTok = 200 millicents; 400 out at 500c/MTok = 200.
	if st != "settled" || in != 2000 || out != 400 || cost != 400 {
		t.Errorf("settled: %s in=%d out=%d cost=%d", st, in, out, cost)
	}
	// A request whose worst case passes the cap never reaches the provider.
	// (An owner cap of $0 leaves no room.)
	if _, err := pool.Exec(ctx, `INSERT INTO ai_spend_limits (workspace_id, monthly_cap_cents) VALUES ($1, 0)`, wss[0].ID); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	err := ask(ctx, 1000)
	if le, ok := IsLimit(err); !ok || le.Platform {
		t.Errorf("over the cap: %v", err)
	}
	if calls.Load() != before {
		t.Error("a refused call reached the provider")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM ai_spend_limits`); err != nil {
		t.Fatal(err)
	}
	// A provider error releases the reservation.
	status = http.StatusBadRequest
	if err := ask(ctx, 1000); err == nil {
		t.Error("provider error not returned")
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM ai_spend_events ORDER BY id DESC LIMIT 1`).Scan(&st); err != nil || st != "released" {
		t.Errorf("after a provider error: %s %v", st, err)
	}
	// An answer we stopped waiting for counts at its worst case: the provider
	// may have done the work.
	status = http.StatusOK
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // or the server never sees the client leave
		<-r.Context().Done()
	}))
	defer slow.Close()
	hurried, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	late := anthropic.NewClient(option.WithBaseURL(slow.URL), option.WithAPIKey("test"), option.WithMaxRetries(0), g.Option())
	if _, err := late.Messages.New(hurried, anthropic.MessageNewParams{Model: "claude-test", MaxTokens: 1000,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hello"))}}); err == nil {
		t.Error("a timeout was not returned")
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM ai_spend_events ORDER BY id DESC LIMIT 1`).Scan(&st); err != nil || st != "settled" {
		t.Errorf("after a timeout: %s %v", st, err)
	}
	// With no guard, only the platform stop applies.
	var nilGuard *Guard
	t.Setenv("AI_SPEND_KILL", "1")
	c2 := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0), nilGuard.Option())
	if _, err := c2.Messages.New(ctx, anthropic.MessageNewParams{Model: "claude-test", MaxTokens: 10,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))}}); err == nil {
		t.Error("kill switch ignored without a guard")
	}
}

// The owner's view (#905): spending by feature this month, the cap in
// force, and a cap only an owner or admin of the business can set.
func TestUsageAndOwnerCap(t *testing.T) {
	pool, wss := spendPool(t, "aispend_usage")
	g := guardFor(pool)
	ctx := context.Background()
	var ids []int
	for i, role := range []string{"owner", "member", ""} {
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, fmt.Sprintf("u%d@example.com", i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if role != "" {
			if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, wss[0].ID, id, role); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, id)
	}
	owner, member, stranger := ids[0], ids[1], ids[2]
	a := WithWorkspace(context.Background(), wss[0])
	for i, f := range []string{"command", "command", "product_photo"} {
		id, err := g.Reserve(WithFeature(a, f), "", "m", 100)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := g.Settle(ctx, id, "m", 100, 100); err != nil { // fallback: 150 + 750 = 900 millicents
				t.Fatal(err)
			}
		}
	}
	released, _ := g.Reserve(WithFeature(a, "guide"), "", "m", 500)
	_ = g.Release(ctx, released)
	// Another business's spending never shows.
	if _, err := g.Reserve(WithFeature(WithWorkspace(ctx, wss[1]), "command"), "", "m", 0); err != nil {
		t.Fatal(err)
	}

	u, err := g.Usage(ctx, wss[0])
	if err != nil {
		t.Fatal(err)
	}
	// 900 + 900 settled + 100 reserved = 1,900 millicents: 2 cents rounded up.
	if u.SpentCents != 2 || u.PlanCapCents != 10 || u.CapCents != 10 || u.OwnerCapCents != nil || len(u.Features) != 2 ||
		u.Features[0].Feature != "command" || u.Features[0].Calls != 2 || u.Features[0].Cents != 2 || u.Features[1].Feature != "product_photo" {
		t.Errorf("usage %+v", u)
	}

	five := int64(5)
	if err := g.SetOwnerCap(ctx, wss[0].ID, member, &five); !errors.Is(err, ErrNotManager) {
		t.Errorf("member: %v", err)
	}
	if err := g.SetOwnerCap(ctx, wss[0].ID, stranger, &five); !errors.Is(err, ErrNotManager) {
		t.Errorf("stranger: %v", err)
	}
	if err := g.SetOwnerCap(ctx, wss[1].ID, owner, &five); !errors.Is(err, ErrNotManager) {
		t.Errorf("owner of another business: %v", err)
	}
	if err := g.SetOwnerCap(ctx, wss[0].ID, owner, &five); err != nil {
		t.Fatal(err)
	}
	if u, _ := g.Usage(ctx, wss[0]); u.OwnerCapCents == nil || *u.OwnerCapCents != 5 || u.CapCents != 5 {
		t.Errorf("after setting $0.05: %+v", u)
	}
	thousand := int64(100000)
	_ = g.SetOwnerCap(ctx, wss[0].ID, owner, &thousand)
	if u, _ := g.Usage(ctx, wss[0]); u.CapCents != 10 {
		t.Errorf("an owner cap above the plan's raised it: %+v", u)
	}
	if err := g.SetOwnerCap(ctx, wss[0].ID, owner, nil); err != nil {
		t.Fatal(err)
	}
	if u, _ := g.Usage(ctx, wss[0]); u.OwnerCapCents != nil {
		t.Errorf("cleared cap still set: %+v", u)
	}
	if err := g.SetOwnerCap(ctx, wss[0].ID, member, nil); !errors.Is(err, ErrNotManager) {
		t.Errorf("member cleared the cap: %v", err)
	}
}

func TestPricesHas(t *testing.T) {
	p, err := ParsePrices("claude-haiku*=100:500,exact-model=1:2")
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]bool{"exact-model": true, "claude-haiku-5-5": true, "exact-model-2": false, "claude-opus-5-5": false, "": false} {
		if got := p.Has(model); got != want {
			t.Errorf("Has(%q) = %v, want %v", model, got, want)
		}
	}
	if (Prices{}).Has("anything") {
		t.Error("an empty table prices nothing")
	}
}
