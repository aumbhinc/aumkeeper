package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

type GuideModel interface {
	Guide(context.Context, string, bool) (string, error)
}

func GuideHandler(model GuideModel, budget *RateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "Expected JSON POST", 400)
			return
		}
		var input struct {
			Question string `json:"question"`
			Draft    bool   `json:"draft"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(input.Question) == "" || len([]rune(input.Question)) > 600 {
			http.Error(w, "Invalid question", 400)
			return
		}
		if !budget.Allow("all") {
			http.Error(w, "Daily limit reached", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		answer, err := model.Guide(ctx, input.Question, input.Draft)
		if err != nil {
			http.Error(w, "Guide unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, answer)
	}
}
