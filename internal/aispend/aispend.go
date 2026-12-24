// Package aispend meters and caps what each business spends on AI model
// calls (#905).
//
// Every model request is reserved before it is sent and settled after it:
//
//  1. Reserve: inside one transaction under an advisory lock, the guard
//     adds the request's worst-case cost (its input size and max_tokens at
//     the model's price) to what is already spent or reserved, and refuses
//     the request if that would pass a cap: the business's monthly cap, the
//     public website helper's daily cap, or the platform's daily cap. The
//     lock makes concurrent requests queue for that check, so they cannot
//     together overshoot a cap by more than nothing: each reservation
//     counts the ones before it.
//  2. Settle: after the model answers, the reservation becomes the actual
//     cost, from the token counts the provider reports. A failed request is
//     released, unless the caller cancelled it after it was sent: then it
//     counts at its worst case. A reservation never settled (a crash) stops
//     counting after reservationTTL.
//
// Costs are estimates from a price table (Prices), kept in millicents
// (1/1000 of a cent). Unknown models are priced at the conservative
// fallback, so a new model can never be cheaper than it looks.
//
// The guard sits in front of the SDK as request middleware (Middleware), so
// every call made with a client built with Option is covered, whatever the
// feature. A request with no business in its context is the public website
// helper's.
package aispend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/domain"
)

// reservationTTL is how long an unsettled reservation keeps counting.
const reservationTTL = 15 * time.Minute

// LimitError refuses a model call that would pass a cap. Message is for
// the person; Platform is true for a platform-wide stop.
type LimitError struct {
	Message  string
	Platform bool
	// Retry is true when trying again soon may help: the allowance could
	// not be checked. A reached cap or a platform pause is not retried.
	Retry bool
}

func (e *LimitError) Error() string { return "aispend: " + e.Message }

// IsLimit reports whether err is a spending refusal and returns it.
func IsLimit(err error) (*LimitError, bool) {
	var le *LimitError
	ok := errors.As(err, &le)
	return le, ok
}

// Price is what a model costs, in cents per million tokens.
type Price struct {
	InCentsPerMTok, OutCentsPerMTok int64
}

// FallbackPrice is used for a model not in the table: deliberately high.
var FallbackPrice = Price{InCentsPerMTok: 1500, OutCentsPerMTok: 7500}

// Prices maps a model name, or a prefix of it ending in "*", to its price.
type Prices map[string]Price

// For returns a model's price: an exact entry, else the longest matching
// prefix entry, else FallbackPrice.
func (p Prices) For(model string) Price {
	if pr, ok := p[model]; ok {
		return pr
	}
	best, bestLen := FallbackPrice, -1
	for k, pr := range p {
		if pre, ok := strings.CutSuffix(k, "*"); ok && strings.HasPrefix(model, pre) && len(pre) > bestLen {
			best, bestLen = pr, len(pre)
		}
	}
	return best
}

// Millicents is the cost of in input and out output tokens, rounded up.
func (p Price) Millicents(in, out int64) int64 {
	if in < 0 {
		in = 0
	}
	if out < 0 {
		out = 0
	}
	// cents per MTok / 1e6 tokens = cents per token; *1000 = millicents.
	return ceilDiv(in*p.InCentsPerMTok+out*p.OutCentsPerMTok, 1000)
}

func ceilDiv(a, b int64) int64 { return (a + b - 1) / b }

// ParsePrices reads "model=in:out,prefix*=in:out" (cents per million
// tokens). Empty means no entries.
func ParsePrices(s string) (Prices, error) {
	p := Prices{}
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, rates, ok := strings.Cut(item, "=")
		in, out, ok2 := strings.Cut(rates, ":")
		inC, err1 := strconv.ParseInt(strings.TrimSpace(in), 10, 64)
		outC, err2 := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if !ok || !ok2 || err1 != nil || err2 != nil || inC < 0 || outC < 0 || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("aispend: bad price %q; want model=in:out in cents per million tokens", item)
		}
		p[strings.TrimSpace(name)] = Price{InCentsPerMTok: inC, OutCentsPerMTok: outC}
	}
	return p, nil
}

// Config is the spending policy. Caps are in cents; zero blocks.
type Config struct {
	// Disabled stops every model call (AI_SPEND_KILL=1).
	Disabled bool
	// PlatformDailyCents caps all businesses and the website helper
	// together per UTC day.
	PlatformDailyCents int64
	// PublicDailyCents caps the public website helper per UTC day.
	PublicDailyCents int64
	// PlanMonthlyCents caps a business per UTC calendar month by plan.
	PlanMonthlyCents map[domain.Tier]int64
	Prices           Prices
}

// Default caps. They are deliberately low until the founder sets them.
const (
	DefaultPlatformDailyCents     = 5000  // $50 a day for the whole platform
	DefaultPublicDailyCents       = 300   // $3 a day for the website helper
	DefaultFreeMonthlyCents       = 50    // $0.50
	DefaultIntelligentMonthlyCent = 1500  // $15 of a $69 plan
	DefaultSpecialistMonthlyCents = 15000 // $150
)

// ConfigFromEnv reads the policy from the environment, with the defaults
// above. A malformed value is an error, so the app does not start with a
// cap it did not mean.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	c := Config{
		Disabled:           getenv("AI_SPEND_KILL") == "1",
		PlatformDailyCents: DefaultPlatformDailyCents,
		PublicDailyCents:   DefaultPublicDailyCents,
		PlanMonthlyCents: map[domain.Tier]int64{
			domain.TierFree:        DefaultFreeMonthlyCents,
			domain.TierIntelligent: DefaultIntelligentMonthlyCent,
			domain.TierSpecialist:  DefaultSpecialistMonthlyCents,
		},
	}
	read := func(name string, dst *int64) error {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("aispend: %s must be a whole number of cents, got %q", name, v)
		}
		*dst = n
		return nil
	}
	if err := read("AI_PLATFORM_DAILY_CAP_CENTS", &c.PlatformDailyCents); err != nil {
		return Config{}, err
	}
	if err := read("AI_PUBLIC_DAILY_CAP_CENTS", &c.PublicDailyCents); err != nil {
		return Config{}, err
	}
	for tier, name := range map[domain.Tier]string{
		domain.TierFree:        "AI_FREE_MONTHLY_CAP_CENTS",
		domain.TierIntelligent: "AI_INTELLIGENT_MONTHLY_CAP_CENTS",
		domain.TierSpecialist:  "AI_SPECIALIST_MONTHLY_CAP_CENTS",
	} {
		v := c.PlanMonthlyCents[tier]
		if err := read(name, &v); err != nil {
			return Config{}, err
		}
		c.PlanMonthlyCents[tier] = v
	}
	prices, err := ParsePrices(getenv("AI_PRICES"))
	if err != nil {
		return Config{}, err
	}
	c.Prices = prices
	return c, nil
}

// Guard enforces Config on Pool.
type Guard struct {
	Pool   *pgxpool.Pool
	Config Config
	// Tier is a business's plan, for its cap. An error refuses the call.
	Tier func(ctx context.Context, ws domain.Workspace) (domain.Tier, error)
}

type scopeKey struct{}
type featureKey struct{}

// WithWorkspace marks ctx as a request of business ws. The signed-in
// session sets it (handlers.WithAccount); without it a call counts as the
// public website helper's.
func WithWorkspace(ctx context.Context, ws domain.Workspace) context.Context {
	return context.WithValue(ctx, scopeKey{}, ws)
}

// WithFeature names what a model call is for, in the usage report.
func WithFeature(ctx context.Context, feature string) context.Context {
	return context.WithValue(ctx, featureKey{}, feature)
}

func scope(ctx context.Context) (*domain.Workspace, string) {
	feature, _ := ctx.Value(featureKey{}).(string)
	if feature == "" {
		feature = "aum"
	}
	if ws, ok := ctx.Value(scopeKey{}).(domain.Workspace); ok && ws.ID > 0 {
		return &ws, feature
	}
	return nil, feature
}

// Messages people see when a call is refused.
const (
	msgBusiness = "This business has used its AI allowance for this month, so Aum is paused until the 1st. Everything you do by hand keeps working."
	msgPublic   = "The website helper is resting for today. Please try again tomorrow, or contact the store directly."
	msgPlatform = "Aum is paused for a moment while we check something on our side. Everything you do by hand keeps working."
	msgUnknown  = "Aum couldn't check this business's AI allowance just now, so nothing was sent. Try again in a moment."
)

// Reserve records a reservation of estimate millicents for one model call
// and returns its id, or a *LimitError if it would pass a cap.
func (g *Guard) Reserve(ctx context.Context, feature, model string, estimate int64) (int64, error) {
	if g.Config.Disabled {
		return 0, &LimitError{Message: msgPlatform, Platform: true}
	}
	ws, f := scope(ctx)
	if feature == "" {
		feature = f
	}
	var wsID *int
	capMillicents := g.Config.PublicDailyCents * 1000
	if ws != nil {
		tier, err := g.Tier(ctx, *ws)
		if err != nil {
			return 0, &LimitError{Message: msgUnknown, Retry: true}
		}
		capMillicents = g.Config.PlanMonthlyCents[tier] * 1000
		id := ws.ID
		wsID = &id
	}
	tx, err := g.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// One lock for every reservation: the checks below read sums that any
	// concurrent reservation would change.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(905, 0)`); err != nil {
		return 0, err
	}
	const counted = `COALESCE(SUM(CASE WHEN status = 'settled' THEN cost_millicents
		WHEN status = 'reserved' AND created_at > now() - make_interval(secs => $1) THEN reserved_millicents
		ELSE 0 END), 0)`
	ttl := reservationTTL.Seconds()
	var platform int64
	if err := tx.QueryRow(ctx, `SELECT `+counted+` FROM ai_spend_events
		WHERE created_at >= date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, ttl).Scan(&platform); err != nil {
		return 0, err
	}
	if platform+estimate > g.Config.PlatformDailyCents*1000 {
		return 0, &LimitError{Message: msgPlatform, Platform: true}
	}
	var spent int64
	if wsID == nil {
		err = tx.QueryRow(ctx, `SELECT `+counted+` FROM ai_spend_events WHERE workspace_id IS NULL
			AND created_at >= date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, ttl).Scan(&spent)
	} else {
		var ownerCap int64
		switch err := tx.QueryRow(ctx, `SELECT monthly_cap_cents FROM ai_spend_limits WHERE workspace_id = $1`, *wsID).Scan(&ownerCap); {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return 0, err
		case ownerCap*1000 < capMillicents:
			capMillicents = ownerCap * 1000
		}
		err = tx.QueryRow(ctx, `SELECT `+counted+` FROM ai_spend_events WHERE workspace_id = $2
			AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, ttl, *wsID).Scan(&spent)
	}
	if err != nil {
		return 0, err
	}
	if spent+estimate > capMillicents {
		if wsID == nil {
			return 0, &LimitError{Message: msgPublic}
		}
		return 0, &LimitError{Message: msgBusiness}
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO ai_spend_events (workspace_id, feature, model, status, reserved_millicents)
		VALUES ($1, $2, $3, 'reserved', $4) RETURNING id`, wsID, clip(feature, 40), clip(model, 80), estimate).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// Settle turns reservation id into the actual cost of in and out tokens of
// model. Settling twice changes nothing.
func (g *Guard) Settle(ctx context.Context, id int64, model string, in, out int64) error {
	cost := g.Config.Prices.For(model).Millicents(in, out)
	_, err := g.Pool.Exec(ctx, `UPDATE ai_spend_events SET status = 'settled', model = $2, input_tokens = $3,
		output_tokens = $4, cost_millicents = $5, settled_at = now() WHERE id = $1 AND status = 'reserved'`,
		id, clip(model, 80), in, out, cost)
	return err
}

// Release drops reservation id: the call failed and was not billed.
func (g *Guard) Release(ctx context.Context, id int64) error {
	_, err := g.Pool.Exec(ctx, `UPDATE ai_spend_events SET status = 'released', settled_at = now()
		WHERE id = $1 AND status = 'reserved'`, id)
	return err
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Has reports whether model has a price of its own, exact or by prefix,
// rather than FallbackPrice.
func (p Prices) Has(model string) bool {
	if _, ok := p[model]; ok {
		return true
	}
	for k := range p {
		if pre, ok := strings.CutSuffix(k, "*"); ok && strings.HasPrefix(model, pre) {
			return true
		}
	}
	return false
}
