package alerts

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeNotifier struct {
	mu   sync.Mutex
	keys []string
}

func (f *fakeNotifier) Report(key, summary, detail string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, key)
}

func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.keys)
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestWindowAlertsOncePerWindow(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	w := &Window{Threshold: 3, Every: 10 * time.Minute, Now: clk.now}
	var fired int
	for i := 0; i < 8; i++ {
		if w.Note() {
			fired++
		}
		clk.advance(time.Second)
	}
	if fired != 1 {
		t.Fatalf("fired %d times in one window, want 1", fired)
	}
	clk.advance(10 * time.Minute)
	for i := 0; i < 3; i++ {
		if w.Note() {
			fired++
		}
	}
	if fired != 2 {
		t.Fatalf("fired %d times over two windows, want 2", fired)
	}
}

func TestWindowBelowThresholdIsSilent(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	w := &Window{Threshold: 3, Every: time.Minute, Now: clk.now}
	for i := 0; i < 5; i++ {
		if w.Note() {
			t.Fatal("alerted below the threshold")
		}
		clk.advance(30 * time.Second) // each event falls in a fresh window
	}
}

func TestStallAlertsOnceThenAgainAfterRecovery(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	last := clk.t
	n := &fakeNotifier{}
	s := &Stall{Last: func() time.Time { return last }, MaxAge: 5 * time.Minute, Now: clk.now, Notifier: n, Key: "k"}

	clk.advance(4 * time.Minute)
	s.Check()
	if n.count() != 0 {
		t.Fatal("alerted while healthy")
	}
	clk.advance(2 * time.Minute) // 6 minutes without a pass
	for i := 0; i < 5; i++ {
		s.Check()
		clk.advance(time.Minute)
	}
	if n.count() != 1 {
		t.Fatalf("alerts during one stall = %d, want 1", n.count())
	}
	last = clk.t // recovers
	s.Check()
	clk.advance(6 * time.Minute) // stalls again
	s.Check()
	s.Check()
	if n.count() != 2 {
		t.Fatalf("alerts after a second stall = %d, want 2", n.count())
	}
}

func TestStallNotStartedIsSilent(t *testing.T) {
	n := &fakeNotifier{}
	s := &Stall{Last: func() time.Time { return time.Time{} }, MaxAge: time.Minute, Notifier: n}
	if s.Check() || n.count() != 0 {
		t.Fatal("alerted for a worker that never started")
	}
}

func TestStallRunStopsOnCancel(t *testing.T) {
	s := &Stall{Last: func() time.Time { return time.Time{} }, Notifier: &fakeNotifier{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, time.Millisecond); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

func TestNilReporterIsNoOp(t *testing.T) {
	var r *Reporter
	var n Notifier = r
	n.Report("k", "s", "d") // must not panic
}
