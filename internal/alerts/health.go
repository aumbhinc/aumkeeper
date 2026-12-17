package alerts

import (
	"context"
	"sync"
	"time"
)

// Notifier is what health watchers need from a Reporter, so tests can
// substitute a fake. A nil *Reporter satisfies it and only logs (#960).
type Notifier interface {
	Report(key, summary, detail string)
}

// Window counts events and says, exactly once per window, when their
// number reaches Threshold. The window opens at the first event and closes
// after Every; the next event then opens a new one. Safe for concurrent
// use. The zero Window with Threshold > 0 and Every > 0 is ready.
type Window struct {
	Threshold int
	Every     time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	start   time.Time
	n       int
	alerted bool
}

// Note records one event and returns true only for the event that makes
// the count reach Threshold in this window.
func (w *Window) Note() bool {
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	t := now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n == 0 || t.Sub(w.start) >= w.Every {
		w.start, w.n, w.alerted = t, 0, false
	}
	w.n++
	if w.n >= w.Threshold && !w.alerted {
		w.alerted = true
		return true
	}
	return false
}

// Stall alerts when a worker's last completed pass is older than MaxAge.
// It alerts once per stall: not again on every check, only after the
// worker has completed a pass and then stalled anew.
type Stall struct {
	// Last returns when the worker last completed a pass; the zero time
	// means it has not started, which is never a stall.
	Last   func() time.Time
	MaxAge time.Duration
	// Now is the clock; nil means time.Now.
	Now      func() time.Time
	Notifier Notifier
	Key      string
	Summary  string
	Detail   string

	mu         sync.Mutex
	alertedFor time.Time // the Last value an alert was already sent for
}

// Check alerts if the worker has stalled. It reports whether it alerted.
func (s *Stall) Check() bool {
	if s == nil || s.Last == nil || s.Notifier == nil {
		return false
	}
	last := s.Last()
	if last.IsZero() {
		return false
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	s.mu.Lock()
	if now().Sub(last) <= s.MaxAge || last.Equal(s.alertedFor) {
		s.mu.Unlock()
		return false
	}
	s.alertedFor = last
	s.mu.Unlock()
	s.Notifier.Report(s.Key, s.Summary, s.Detail)
	return true
}

// Run checks every interval until ctx ends.
func (s *Stall) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Check()
		}
	}
}
