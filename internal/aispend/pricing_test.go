package aispend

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

// Cache writes cost more than plain input, and a fallback answer's top-level
// counts leave out the declined attempt (#1473).
func TestChargeNeverUnderstatesCacheWritesOrFallbacks(t *testing.T) {
	prices := Prices{"asked": {InCentsPerMTok: 1000, OutCentsPerMTok: 5000}, "served": {InCentsPerMTok: 100, OutCentsPerMTok: 500}}
	for _, tc := range []struct {
		name, model, usage string
		in, out, cost      int64
	}{
		{"plain", "asked", `{"input_tokens":1000,"output_tokens":100}`, 1000, 100, 1500},
		{"5 minute write", "asked", `{"input_tokens":100,"cache_creation_input_tokens":1000,"output_tokens":0}`, 1100, 0, 1350},
		{"1 hour write", "asked", `{"input_tokens":0,"cache_creation_input_tokens":1000,"output_tokens":1,
			"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600}}`, 1000, 1, 1705},
		{"read stays at input price", "asked", `{"input_tokens":0,"cache_read_input_tokens":1000,"output_tokens":0}`, 1000, 0, 1000},
		{"declined attempt at its own price", "served", `{"input_tokens":400,"output_tokens":200,"iterations":[
			{"type":"message","model":"asked","input_tokens":500,"output_tokens":0},
			{"type":"fallback_message","model":"served","input_tokens":400,"output_tokens":200}]}`, 900, 200, 640},
		{"one iteration is not counted twice", "asked", `{"input_tokens":1000,"output_tokens":100,"iterations":[
			{"type":"message","input_tokens":1000,"output_tokens":100}]}`, 1000, 100, 1500},
	} {
		var u usage
		if err := json.Unmarshal([]byte(tc.usage), &u); err != nil {
			t.Fatal(err)
		}
		if in, out, cost := prices.charge(tc.model, u); in != tc.in || out != tc.out || cost != tc.cost {
			t.Errorf("%s: in %d out %d cost %d, want %d %d %d", tc.name, in, out, cost, tc.in, tc.out, tc.cost)
		}
	}
}

func TestEstimateCountsTheCacheWritePremium(t *testing.T) {
	g := &Guard{Config: Config{Prices: Prices{"m": {InCentsPerMTok: 1000}}}}
	// The same request, with and without asking for a cache. A user's text
	// that only mentions cache_control is not asking.
	body := func(control, text string) []byte {
		return []byte(`{"model":"m","max_tokens":1,"system":[{"type":"text","text":"` + strings.Repeat("a", 3000) + `"` + control + `}],"messages":[{"role":"user","content":"` + text + `"}]}`)
	}
	for _, tc := range []struct {
		control string
		percent int
	}{{`,"cache_control":{"type":"ephemeral"}`, 125}, {`,"cache_control":{"type":"ephemeral","ttl":"1h"}`, 200}} {
		asking := body(tc.control, "hi")
		_, got := g.estimate(asking)
		if want := int64((len(asking) + 2) / 3 * tc.percent / 100); got < want || got > want+2 {
			t.Errorf("%d%%: estimate %d, want about %d", tc.percent, got, want)
		}
	}
	quoted := body("", `\"cache_control\"`)
	if _, got := g.estimate(quoted); got != int64((len(quoted)+2)/3) {
		t.Errorf("text mentioning cache_control: estimate %d", got)
	}
}

// Through the real SDK client, the stored cost includes the write premium.
func TestMiddlewareSettlesCacheWritesAtTheirPrice(t *testing.T) {
	pool, _ := spendPool(t, "aispend_cache")
	g := guardFor(pool)
	g.Config.Prices = Prices{"claude-test": {InCentsPerMTok: 1000, OutCentsPerMTok: 5000}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":"end_turn",
			"usage":{"input_tokens":10,"cache_creation_input_tokens":1000,"output_tokens":10}}`)
	}))
	defer srv.Close()
	client := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0), g.Option())
	if _, err := client.Messages.New(context.Background(), anthropic.MessageNewParams{Model: "claude-test", MaxTokens: 50,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))}}); err != nil {
		t.Fatal(err)
	}
	var in, cost int64
	if err := pool.QueryRow(context.Background(), `SELECT input_tokens, cost_millicents FROM ai_spend_events`).Scan(&in, &cost); err != nil {
		t.Fatal(err)
	}
	// (10 + 1000*1.25) * 1000c + 10 * 5000c per MTok = 1,310 millicents;
	// plain input pricing would have stored 1,060.
	if in != 1010 || cost != 1310 {
		t.Errorf("stored %d tokens, %d millicents", in, cost)
	}
}
