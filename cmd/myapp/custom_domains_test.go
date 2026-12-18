package main

import (
	"context"
	"errors"
	"testing"
)

type fakeActiveHosts map[string]int // host -> workspace ID

func (f fakeActiveHosts) ActiveHost(_ context.Context, host string) (string, int, bool, error) {
	ws, ok := f[host]
	if !ok {
		return "", 0, false, nil
	}
	return "shop-" + host, ws, true, nil
}

// #1069: a custom domain is served only while its workspace's plan includes
// one; an unreadable plan is an error (503), never a served shop.
func TestEntitledHostLookup(t *testing.T) {
	hosts := fakeActiveHosts{"paid.example.com": 1, "lapsed.example.com": 2, "unknown-plan.example.com": 3}
	plans := func(_ context.Context, ws int) (bool, error) {
		switch ws {
		case 1:
			return true, nil
		case 2:
			return false, nil
		}
		return false, errors.New("db down")
	}
	lookup := entitledHostLookup(hosts, plans)
	ctx := context.Background()
	if slug, ok, err := lookup(ctx, "paid.example.com"); err != nil || !ok || slug != "shop-paid.example.com" {
		t.Errorf("paid: %q %t %v", slug, ok, err)
	}
	if slug, ok, err := lookup(ctx, "lapsed.example.com"); err != nil || ok || slug != "" {
		t.Errorf("lapsed served: %q %t %v", slug, ok, err)
	}
	if _, ok, err := lookup(ctx, "unknown-plan.example.com"); err == nil || ok {
		t.Errorf("unknown plan: ok=%t err=%v; want an error", ok, err)
	}
	if _, ok, err := lookup(ctx, "nobody.example.com"); err != nil || ok {
		t.Errorf("unknown host: ok=%t err=%v", ok, err)
	}
}
