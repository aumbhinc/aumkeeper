package aispend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptrace"
	"os"
	"strings"
	"sync/atomic"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// imageTokens is what one image is assumed to cost before the call. The
// provider downscales a large image to at most 4,784 tokens on the models
// with high-resolution vision, and to 1,568 on the others, so this is an
// upper bound for one image (read 23 Dec 2026):
// https://platform.claude.com/docs/en/build-with-claude/vision
const imageTokens = 4784

// pdfTokens is what one PDF is assumed to cost before the call: a menu of
// about 20 pages, each read as text and as an image. The real count is
// charged afterwards.
const pdfTokens = 20 * (imageTokens + 1500)

// maxBody is the most of a request or response the guard reads.
const maxBody = 32 << 20

// Option returns the client option that puts g in front of every model
// call. A nil Guard still honours AI_SPEND_KILL, so the platform stop works
// even where no database is configured.
func (g *Guard) Option() option.RequestOption {
	return option.WithMiddleware(g.middleware)
}

func (g *Guard) middleware(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	if g == nil {
		if os.Getenv("AI_SPEND_KILL") == "1" {
			return nil, &LimitError{Message: msgPlatform, Platform: true}
		}
		return next(req)
	}
	// Only message creation is billed; token counting and the like pass.
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/messages") {
		return next(req)
	}
	body, err := readBody(req)
	if err != nil {
		return nil, err
	}
	model, estimate := g.estimate(body)
	ctx := req.Context()
	_, feature := scope(ctx)
	id, err := g.Reserve(ctx, feature, model, estimate)
	if err != nil {
		return nil, err
	}
	// A connection for this request means it may have left for the provider;
	// without one it certainly has not.
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { sent.Store(true) },
	}))
	// Settling must happen even if the caller gave up.
	after := context.WithoutCancel(ctx)
	resp, err := next(req)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// We stopped waiting, but the provider may have done the work and
		// bill it: keep the worst case (review of #1404).
		if serr := g.settleEstimate(after, id, model, estimate); serr != nil {
			log.Printf("⚠️ aispend settle %d: %v", id, serr)
		}
		return resp, err
	}
	if err != nil || resp == nil || resp.StatusCode >= 300 {
		// The person left after the request was sent: the provider may still
		// do the work and bill it, so keep the worst case (#1431).
		if err != nil && sent.Load() && errors.Is(ctx.Err(), context.Canceled) {
			if serr := g.settleEstimate(after, id, model, estimate); serr != nil {
				log.Printf("⚠️ aispend settle %d: %v", id, serr)
			}
			return resp, err
		}
		if rerr := g.Release(after, id); rerr != nil {
			log.Printf("⚠️ aispend release %d: %v", id, rerr)
		}
		return resp, err
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		// A stream's usage arrives at its end; charge the reservation.
		if serr := g.settleEstimate(after, id, model, estimate); serr != nil {
			log.Printf("⚠️ aispend settle %d: %v", id, serr)
		}
		return resp, nil
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	var answer struct {
		Model string `json:"model"`
		Usage usage  `json:"usage"`
	}
	if rerr != nil || json.Unmarshal(raw, &answer) != nil || (answer.Usage.In == 0 && answer.Usage.Out == 0) {
		// Billed but unreadable: keep the worst case.
		if serr := g.settleEstimate(after, id, model, estimate); serr != nil {
			log.Printf("⚠️ aispend settle %d: %v", id, serr)
		}
		return resp, nil
	}
	if answer.Model != "" {
		model = answer.Model
	}
	in, out, cost := g.Config.Prices.charge(model, answer.Usage)
	if serr := g.settleCost(after, id, model, in, out, cost); serr != nil {
		log.Printf("⚠️ aispend settle %d: %v", id, serr)
	}
	return resp, nil
}

// settleEstimate settles a reservation at its own amount.
func (g *Guard) settleEstimate(ctx context.Context, id int64, model string, estimate int64) error {
	_, err := g.Pool.Exec(ctx, `UPDATE ai_spend_events SET status = 'settled', model = $2,
		cost_millicents = reserved_millicents, settled_at = now() WHERE id = $1 AND status = 'reserved'`, id, clip(model, 80))
	return err
}

// readBody reads the request body and puts it back for the next handler.
func readBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(req.Body, maxBody))
	req.Body.Close()
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(b))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	req.ContentLength = int64(len(b))
	return b, nil
}

// estimate is the worst-case cost of a request body, in millicents: its
// text at about 3 bytes a token, each image or PDF as above, and max_tokens
// of output, at the model's price.
func (g *Guard) estimate(body []byte) (string, int64) {
	var req struct {
		Model     string `json:"model"`
		MaxTokens int64  `json:"max_tokens"`
	}
	_ = json.Unmarshal(body, &req)
	var tree any
	textBytes, media, percent := int64(len(body)), int64(0), int64(100)
	if json.Unmarshal(body, &tree) == nil {
		percent = cacheWritePercent(tree)
		walkMedia(tree, &textBytes, &media)
	}
	// A prompt that asks to be cached may be charged the write premium.
	in := ceilDiv(((textBytes+2)/3+media)*percent, 100)
	out := req.MaxTokens
	if out <= 0 {
		out = 4096
	}
	return req.Model, g.Config.Prices.For(req.Model).Millicents(in, out)
}

// walkMedia finds base64 sources, takes their bytes out of the text count
// and adds what an image or PDF is assumed to cost to tokens.
func walkMedia(v any, textBytes, tokens *int64) {
	switch x := v.(type) {
	case map[string]any:
		if t, _ := x["type"].(string); t == "base64" {
			if d, ok := x["data"].(string); ok {
				*textBytes -= int64(len(d))
				if x["media_type"] == "application/pdf" {
					*tokens += pdfTokens
				} else {
					*tokens += imageTokens
				}
			}
		}
		for _, c := range x {
			walkMedia(c, textBytes, tokens)
		}
	case []any:
		for _, c := range x {
			walkMedia(c, textBytes, tokens)
		}
	}
}
