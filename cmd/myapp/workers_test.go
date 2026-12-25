package main

import (
	"context"
	"os"
	"regexp"
	"testing"
	"time"
)

// Shutdown waits for the job in hand, starts no new one, and never waits
// past its limit.
func TestShutdownWaitsForTheEmailBeingSent(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	var w workers
	started, sent := make(chan struct{}), false
	w.run(func() {
		close(started)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // the email already claimed
		sent = true
	})
	<-started
	stop()
	if !w.wait(5*time.Second) || !sent {
		t.Error("stopped before the email was sent")
	}
	w.run(func() { t.Error("a job started after the app stopped") })

	var stuck workers
	release := make(chan struct{})
	defer close(release)
	stuck.run(func() { <-release })
	if from := time.Now(); stuck.wait(50*time.Millisecond) || time.Since(from) > 2*time.Second {
		t.Error("a stuck job held up the shutdown")
	}
}

// Fly kills the machine after kill_timeout (5 s unless set), so it must
// outlast both waits.
func TestFlyWaitsLongerThanShutdown(t *testing.T) {
	b, err := os.ReadFile("../../fly.toml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^kill_timeout = "(\w+)"`).FindSubmatch(b)
	if m == nil {
		t.Fatal("fly.toml has no kill_timeout")
	}
	if d, err := time.ParseDuration(string(m[1])); err != nil || d <= requestDrain+emailDrain {
		t.Errorf("kill_timeout %s, %v; shutdown may take %s", m[1], err, requestDrain+emailDrain)
	}
}
