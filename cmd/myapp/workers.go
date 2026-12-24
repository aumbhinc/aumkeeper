package main

import (
	"log"
	"sync"
	"time"
)

// workers runs background jobs that must not be cut off halfway, such as
// sending an email, and lets shutdown wait for them (#1584). Each job must
// return soon after the app's context ends.
type workers struct {
	mu      sync.Mutex
	stopped bool
	wg      sync.WaitGroup
}

// run starts f, unless the app is already stopping.
func (w *workers) run(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		f()
	}()
}

// wait starts nothing more and waits up to limit for the running jobs. It
// reports whether they all finished.
func (w *workers) wait(limit time.Duration) bool {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		log.Printf("⚠️ stopping with email still being sent after %s", limit)
		return false
	}
}
