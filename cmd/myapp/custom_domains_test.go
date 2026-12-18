package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/customdomain"
	"aumkeeper/internal/repository"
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

// domainRows is a customdomain.Store that knows one workspace's rows; only
// ListForWorkspace and Remove are used by certCleaningStore.
type domainRows struct {
	customdomain.Store
	rows    []customdomain.Domain
	removed []int64
}

func (d *domainRows) ListForWorkspace(_ context.Context, ws int) ([]customdomain.Domain, error) {
	var out []customdomain.Domain
	for _, r := range d.rows {
		if r.WorkspaceID == ws {
			out = append(out, r)
		}
	}
	return out, nil
}

func (d *domainRows) Remove(_ context.Context, ws int, id int64) error {
	for _, r := range d.rows {
		if r.ID == id && r.WorkspaceID == ws {
			d.removed = append(d.removed, id)
			return nil
		}
	}
	return customdomain.ErrNotFound
}

type certLog struct {
	customdomain.CertIssuer
	deleted []string
}

func (c *certLog) Delete(_ context.Context, host string) error {
	c.deleted = append(c.deleted, host)
	return nil
}

// #1058 re-review B1: removing a claim that never held the hostname must
// not delete the certificate of the shop that proved it.
func TestCertCleaningStoreDeletesOnlyOwnedCertificates(t *testing.T) {
	for _, tc := range []struct {
		status customdomain.Status
		delete bool
	}{
		{customdomain.StatusPending, false},
		{customdomain.StatusFailed, false},
		{customdomain.StatusVerified, true},
		{customdomain.StatusActive, true},
	} {
		rows := &domainRows{rows: []customdomain.Domain{{ID: 5, WorkspaceID: 2, Hostname: "shared.example.com", Status: tc.status}}}
		certs := &certLog{}
		if err := (certCleaningStore{Store: rows, certs: certs}).Remove(context.Background(), 2, 5); err != nil {
			t.Fatalf("%s: %v", tc.status, err)
		}
		if len(rows.removed) != 1 || (len(certs.deleted) == 1) != tc.delete {
			t.Errorf("%s: removed %v, deleted certs %v; want delete=%t", tc.status, rows.removed, certs.deleted, tc.delete)
		}
	}
	// Another workspace's row: not removed, no certificate touched.
	rows := &domainRows{rows: []customdomain.Domain{{ID: 5, WorkspaceID: 1, Hostname: "shared.example.com", Status: customdomain.StatusActive}}}
	certs := &certLog{}
	if err := (certCleaningStore{Store: rows, certs: certs}).Remove(context.Background(), 2, 5); err == nil || len(certs.deleted) != 0 {
		t.Errorf("cross-workspace remove: err %v, deleted %v", err, certs.deleted)
	}
}

// deleteLog is a handlers.WorkspaceData whose Delete records the workspace,
// or fails with err.
type deleteLog struct {
	handlers.WorkspaceData
	err     error
	deleted []int
}

func (d *deleteLog) Delete(_ context.Context, ws int, _ string) error {
	if d.err != nil {
		return d.err
	}
	d.deleted = append(d.deleted, ws)
	return nil
}

// #1077: deleting a business deletes the certificate of the hostname it
// held, never a pending claim's or another business's, and keeps it when
// the delete is refused.
func TestWorkspaceDeleteRemovesOwnedCertificate(t *testing.T) {
	ctx := context.Background()
	rows := func() *domainRows {
		return &domainRows{rows: []customdomain.Domain{
			{ID: 1, WorkspaceID: 2, Hostname: "mine.example.com", Status: customdomain.StatusActive},
			{ID: 2, WorkspaceID: 2, Hostname: "claim.example.com", Status: customdomain.StatusPending},
			{ID: 3, WorkspaceID: 2, Hostname: "old.example.com", Status: customdomain.StatusFailed},
			{ID: 4, WorkspaceID: 3, Hostname: "other.example.com", Status: customdomain.StatusActive},
		}}
	}

	certs, data := &certLog{}, &deleteLog{}
	if err := (certCleaningWorkspaceData{WorkspaceData: data, domains: rows(), certs: certs}).Delete(ctx, 2, "owner@example.com"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(data.deleted, []int{2}) || !reflect.DeepEqual(certs.deleted, []string{"mine.example.com"}) {
		t.Errorf("deleted workspaces %v, certificates %v; want [2] and [mine.example.com]", data.deleted, certs.deleted)
	}

	certs, data = &certLog{}, &deleteLog{err: repository.ErrPlanActive}
	err := (certCleaningWorkspaceData{WorkspaceData: data, domains: rows(), certs: certs}).Delete(ctx, 2, "owner@example.com")
	if !errors.Is(err, repository.ErrPlanActive) || len(certs.deleted) != 0 {
		t.Errorf("refused delete: err %v, certificates %v; want ErrPlanActive and none", err, certs.deleted)
	}
}
