package handlers

import (
	"bytes"
	"context"
	"image/jpeg"
	"io"
	"net/http"
	"os/exec"
	"time"

	askdemo "aumkeeper/examples/ask-aum"
)

// Practice never opens a business repository or calls a model.
func AskPractice(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	a, ok := AccountFrom(r.Context())
	if !ok || a.IsStore() || !a.CanManageTeam() {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/assistant/practice/scan" {
		scanPractice(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	switch r.URL.Path {
	case "/assistant/practice/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(askdemo.Page)
	case "/assistant/practice/app.js":
		w.Write(askdemo.App)
	case "/assistant/practice/invoice.js":
		w.Write(askdemo.Invoice)
	default:
		http.NotFound(w, r)
	}
}

var scanSlot = make(chan struct{}, 1)

func scanPractice(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "image/jpeg" {
		http.Error(w, "JPEG required", http.StatusUnsupportedMediaType)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "Use a smaller photo", http.StatusRequestEntityTooLarge)
		return
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width > 1600 || cfg.Height > 1600 {
		http.Error(w, "Invalid photo", 400)
		return
	}
	select {
	case scanSlot <- struct{}{}:
		defer func() { <-scanSlot }()
	default:
		http.Error(w, "Scanner busy", http.StatusTooManyRequests)
		return
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		http.Error(w, "Invalid photo", 400)
		return
	}
	// Re-encode to strip metadata and any trailing bytes before invoking OCR.
	var clean bytes.Buffer
	if jpeg.Encode(&clean, img, &jpeg.Options{Quality: 90}) != nil {
		http.Error(w, "Invalid photo", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tesseract", "stdin", "stdout", "--psm", "6")
	cmd.Stdin = &clean
	out, err := cmd.Output()
	if err != nil {
		http.Error(w, "Scan unavailable", http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(out)
}
