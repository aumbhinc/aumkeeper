package aispend

import "context"

// Pricing of one answer's usage block. Sources, read 23 Dec 2026:
//
//   - Cache writes cost more than plain input: 1.25x for the 5-minute
//     cache, 2x for the 1-hour cache.
//     https://platform.claude.com/docs/en/build-with-claude/prompt-caching
//   - With server-side fallback the top-level counts are only the serving
//     attempt's. Every attempt is listed in usage.iterations and is billed
//     at its own model's price.
//     https://platform.claude.com/docs/de/build-with-claude/refusals-and-fallback/server-side-fallback/pricing
//
// Cache reads cost less than plain input but are still priced as plain
// input here, which can only overstate.

// tokens are the counts the provider reports for one attempt.
type tokens struct {
	In          int64 `json:"input_tokens"`
	Out         int64 `json:"output_tokens"`
	CacheCreate int64 `json:"cache_creation_input_tokens"`
	CacheRead   int64 `json:"cache_read_input_tokens"`
	// CacheCreation splits CacheCreate by how long the cache lives.
	CacheCreation struct {
		OneHour int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

type usage struct {
	tokens
	Iterations []struct {
		Model string `json:"model"`
		tokens
	} `json:"iterations"`
}

func (t tokens) input() int64 { return t.In + t.CacheCreate + t.CacheRead }

// cost is the cost of t at price p, in millicents, rounded up.
func (p Price) cost(t tokens) int64 {
	hour := max(t.CacheCreation.OneHour, 0)
	short := max(t.CacheCreate-hour, 0)
	// Input in hundredths of a plain input token.
	in := 100*(max(t.In, 0)+max(t.CacheRead, 0)) + 125*short + 200*hour
	return ceilDiv(in*p.InCentsPerMTok+100*max(t.Out, 0)*p.OutCentsPerMTok, 100_000)
}

// charge is what an answer from model costs, and the tokens to record. It
// is the larger of the top-level counts and the sum over every attempt, so
// a declined attempt that was billed is not left out. A declined attempt
// the provider did not bill is counted too: never less than the bill.
func (p Prices) charge(model string, u usage) (in, out, millicents int64) {
	in, out, millicents = u.input(), u.Out, p.For(model).cost(u.tokens)
	var allIn, allOut, all int64
	for _, a := range u.Iterations {
		m := a.Model
		if m == "" {
			m = model
		}
		allIn += a.input()
		allOut += a.Out
		all += p.For(m).cost(a.tokens)
	}
	return max(in, allIn), max(out, allOut), max(millicents, all)
}

// cacheWritePercent is what a request's input can cost against plain input:
// 200 when it asks for a 1-hour cache, 125 for a 5-minute one, else 100.
func cacheWritePercent(v any) int64 {
	percent := int64(100)
	switch x := v.(type) {
	case map[string]any:
		if c, ok := x["cache_control"].(map[string]any); ok {
			percent = 125
			if c["ttl"] == "1h" {
				percent = 200
			}
		}
		for _, c := range x {
			percent = max(percent, cacheWritePercent(c))
		}
	case []any:
		for _, c := range x {
			percent = max(percent, cacheWritePercent(c))
		}
	}
	return percent
}

// settleCost turns reservation id into a settled cost.
func (g *Guard) settleCost(ctx context.Context, id int64, model string, in, out, cost int64) error {
	_, err := g.Pool.Exec(ctx, `UPDATE ai_spend_events SET status = 'settled', model = $2, input_tokens = $3,
		output_tokens = $4, cost_millicents = $5, settled_at = now() WHERE id = $1 AND status = 'reserved'`,
		id, clip(model, 80), in, out, cost)
	return err
}
