package verify

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/customdomain"
)

const (
	host   = "shop.example.com"
	token  = "0123456789abcdef0123456789abcdef"
	target = "aumkeeper.fly.dev"
)

var notFound = &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
var timeout = &net.DNSError{Err: "i/o timeout", Name: host, IsTimeout: true}

type fakeResolver struct {
	txt      []string
	txtErr   error
	cname    string
	cnameErr error
	hosts    []string
	hostErr  error
}

func (r *fakeResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	if name != "_aumkeeper."+host {
		return nil, notFound
	}
	return r.txt, r.txtErr
}

func (r *fakeResolver) LookupCNAME(_ context.Context, h string) (string, error) {
	if r.cnameErr != nil {
		return "", r.cnameErr
	}
	if r.cname == "" {
		return h + ".", nil // like net.Resolver for a host without a CNAME
	}
	return r.cname, nil
}

func (r *fakeResolver) LookupHost(_ context.Context, _ string) ([]string, error) {
	return r.hosts, r.hostErr
}

type fakeCerts struct {
	addErr, statusErr, deleteErr error
	status                       customdomain.CertStatus
	added, deleted               []string
}

func (f *fakeCerts) Add(_ context.Context, h string) (string, error) {
	if f.addErr != nil {
		return "", f.addErr
	}
	f.added = append(f.added, h)
	return "cert-1", nil
}

func (f *fakeCerts) Status(_ context.Context, _ string) (customdomain.CertStatus, error) {
	return f.status, f.statusErr
}

func (f *fakeCerts) Delete(_ context.Context, h string) error {
	f.deleted = append(f.deleted, h)
	return f.deleteErr
}

type setCall struct {
	id     int64
	status customdomain.Status
	certID string
	msg    string
}

type fakeStore struct {
	mu     sync.Mutex
	due    []customdomain.Domain
	dueErr error
	setErr error
	// takenOn makes SetStatus to this status fail with ErrTaken, as the
	// database does when another workspace proved the hostname first.
	takenOn customdomain.Status
	sets    []setCall
	limit   int
}

func (s *fakeStore) Add(context.Context, int, string, string) (customdomain.Domain, error) {
	return customdomain.Domain{}, errors.New("unused")
}
func (s *fakeStore) ListForWorkspace(context.Context, int) ([]customdomain.Domain, error) {
	return nil, errors.New("unused")
}
func (s *fakeStore) Remove(context.Context, int, int64) error { return errors.New("unused") }
func (s *fakeStore) ActiveSlug(context.Context, string) (string, bool, error) {
	return "", false, errors.New("unused")
}

func (s *fakeStore) DueForCheck(_ context.Context, limit int) ([]customdomain.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit = limit
	return s.due, s.dueErr
}

func (s *fakeStore) SetStatus(_ context.Context, id int64, st customdomain.Status, certID, msg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	if s.takenOn != "" && st == s.takenOn {
		return customdomain.ErrTaken
	}
	s.sets = append(s.sets, setCall{id, st, certID, msg})
	return nil
}

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func newChecker(r *fakeResolver, c *fakeCerts, s *fakeStore) *Checker {
	return &Checker{
		Store: s, Certs: c, Resolver: r,
		CNAMETarget: target,
		AllowedIPs:  []string{"203.0.113.7", "2001:db8::7"},
		Now:         func() time.Time { return now },
	}
}

func domain(st customdomain.Status, age time.Duration) customdomain.Domain {
	return customdomain.Domain{
		ID: 7, WorkspaceID: 3, Hostname: host, Status: st, VerifyToken: token,
		FlyCertID: "", CreatedAt: now.Add(-age),
	}
}

func TestCheckOne(t *testing.T) {
	good := func() *fakeResolver { return &fakeResolver{txt: []string{token}, cname: target + "."} }
	tests := []struct {
		name     string
		d        customdomain.Domain
		r        *fakeResolver
		c        *fakeCerts
		want     customdomain.Status
		wantMsg  string // substring of the recorded LastError; "" means empty
		wantCert string
		wantErr  bool
		added    int
		deleted  int
	}{
		{name: "pending no TXT", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txtErr: notFound}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgTXTMissing},
		{name: "pending wrong TXT", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txt: []string{"v=spf1 -all", "other"}}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgTXTWrong},
		{name: "pending TXT but no routing", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txt: []string{token}, hosts: []string{"198.51.100.1"}}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgRoutingMissing},
		{name: "pending CNAME elsewhere", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txt: []string{token}, cname: "evil.example.net.", hostErr: notFound}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgRoutingMissing},
		{name: "pending mixed IPs not accepted", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txt: []string{token}, hosts: []string{"203.0.113.7", "198.51.100.1"}}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgRoutingMissing},
		{name: "pending DNS timeout", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txtErr: timeout}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgDNSUnavailable},
		{name: "pending CNAME ok -> verified", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txt: []string{token}, cname: "AumKeeper.Fly.Dev."}, c: &fakeCerts{},
			want: customdomain.StatusVerified, wantMsg: MsgCertPending, wantCert: "cert-1", added: 1},
		{name: "pending apex IPs ok -> verified", d: domain(customdomain.StatusPending, time.Hour),
			r: &fakeResolver{txt: []string{" " + token + " "}, hosts: []string{"203.0.113.7", "2001:0db8:0000::7"}}, c: &fakeCerts{},
			want: customdomain.StatusVerified, wantMsg: MsgCertPending, wantCert: "cert-1", added: 1},
		{name: "pending issuer add error stays pending", d: domain(customdomain.StatusPending, time.Hour),
			r: good(), c: &fakeCerts{addErr: errors.New("fly 500")},
			want: customdomain.StatusPending, wantMsg: MsgCertRequest, wantErr: true},
		{name: "pending timeout -> failed", d: domain(customdomain.StatusPending, 72*time.Hour),
			r: &fakeResolver{txtErr: notFound}, c: &fakeCerts{},
			want: customdomain.StatusFailed, wantMsg: MsgTXTMissing},
		{name: "pending just before timeout", d: domain(customdomain.StatusPending, 72*time.Hour-time.Minute),
			r: &fakeResolver{txtErr: notFound}, c: &fakeCerts{},
			want: customdomain.StatusPending, wantMsg: MsgTXTMissing},
		{name: "pending proof after timeout still verifies", d: domain(customdomain.StatusPending, 100*time.Hour),
			r: good(), c: &fakeCerts{},
			want: customdomain.StatusVerified, wantMsg: MsgCertPending, wantCert: "cert-1", added: 1},
		{name: "verified issued -> active", d: func() customdomain.Domain {
			d := domain(customdomain.StatusVerified, time.Hour)
			d.FlyCertID = "cert-9"
			return d
		}(),
			r: good(), c: &fakeCerts{status: customdomain.CertStatus{Issued: true}},
			want: customdomain.StatusActive, wantCert: "cert-9"},
		{name: "verified not issued", d: domain(customdomain.StatusVerified, time.Hour),
			r: good(), c: &fakeCerts{status: customdomain.CertStatus{Detail: "awaiting ACME challenge"}},
			want: customdomain.StatusVerified, wantMsg: "awaiting ACME challenge"},
		{name: "verified status error", d: domain(customdomain.StatusVerified, time.Hour),
			r: good(), c: &fakeCerts{statusErr: errors.New("fly down")},
			want: customdomain.StatusVerified, wantMsg: MsgCertStatus, wantErr: true},
		{name: "active still good", d: domain(customdomain.StatusActive, time.Hour),
			r: good(), c: &fakeCerts{}, want: customdomain.StatusActive},
		{name: "active DNS outage keeps serving", d: domain(customdomain.StatusActive, time.Hour),
			r: &fakeResolver{txtErr: timeout}, c: &fakeCerts{},
			want: customdomain.StatusActive, wantMsg: MsgDNSUnavailable},
		{name: "active TXT lost -> removed", d: domain(customdomain.StatusActive, time.Hour),
			r: &fakeResolver{txtErr: notFound, cname: target}, c: &fakeCerts{},
			want: customdomain.StatusRemoved, wantMsg: MsgTXTMissing, deleted: 1},
		{name: "active routing lost -> removed", d: domain(customdomain.StatusActive, time.Hour),
			r: &fakeResolver{txt: []string{token}, cname: "other.host.", hosts: []string{"198.51.100.1"}}, c: &fakeCerts{},
			want: customdomain.StatusRemoved, wantMsg: MsgRoutingMissing, deleted: 1},
		{name: "active lost, delete fails, still removed", d: domain(customdomain.StatusActive, time.Hour),
			r: &fakeResolver{txt: []string{"someone-else"}}, c: &fakeCerts{deleteErr: errors.New("fly 500")},
			want: customdomain.StatusRemoved, wantMsg: MsgProofLost, wantErr: true, deleted: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &fakeStore{}
			got, err := newChecker(tt.r, tt.c, s).CheckOne(context.Background(), tt.d)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %t", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("status = %s, want %s", got, tt.want)
			}
			if len(s.sets) == 0 {
				t.Fatal("no SetStatus call")
			}
			// The last call is the recorded outcome; a pending domain is
			// first claimed (verified) before its certificate is requested.
			call := s.sets[len(s.sets)-1]
			if call.id != tt.d.ID || call.status != tt.want {
				t.Errorf("SetStatus(%d, %s), want (%d, %s)", call.id, call.status, tt.d.ID, tt.want)
			}
			if tt.wantMsg == "" && call.msg != "" {
				t.Errorf("LastError = %q, want empty", call.msg)
			}
			if !strings.Contains(call.msg, tt.wantMsg) {
				t.Errorf("LastError = %q, want it to contain %q", call.msg, tt.wantMsg)
			}
			if strings.Contains(call.msg, token) {
				t.Errorf("LastError leaks the token: %q", call.msg)
			}
			wantCert := tt.wantCert
			if wantCert == "" {
				wantCert = tt.d.FlyCertID
			}
			if call.certID != wantCert {
				t.Errorf("cert id = %q, want %q", call.certID, wantCert)
			}
			if len(tt.c.added) != tt.added || len(tt.c.deleted) != tt.deleted {
				t.Errorf("certs added=%d deleted=%d, want %d/%d", len(tt.c.added), len(tt.c.deleted), tt.added, tt.deleted)
			}
		})
	}
}

func TestCheckOneLeavesFinalStatesAlone(t *testing.T) {
	for _, st := range []customdomain.Status{customdomain.StatusFailed, customdomain.StatusRemoved} {
		s, c := &fakeStore{}, &fakeCerts{}
		got, err := newChecker(&fakeResolver{}, c, s).CheckOne(context.Background(), domain(st, time.Hour))
		if err != nil || got != st || len(s.sets) != 0 || len(c.deleted) != 0 {
			t.Errorf("%s: got %s, %v, sets=%d", st, got, err, len(s.sets))
		}
	}
}

func TestCheckOneSetStatusError(t *testing.T) {
	s := &fakeStore{setErr: errors.New("db down")}
	r := &fakeResolver{txt: []string{token}, cname: target}
	got, err := newChecker(r, &fakeCerts{}, s).CheckOne(context.Background(), domain(customdomain.StatusPending, time.Hour))
	if err == nil || got != customdomain.StatusPending {
		t.Fatalf("got %s, %v; want pending and an error", got, err)
	}
}

func TestRoutingNeedsConfiguredTarget(t *testing.T) {
	// With no CNAME target and no IPs configured, nothing can verify.
	s := &fakeStore{}
	c := &Checker{Store: s, Certs: &fakeCerts{}, Resolver: &fakeResolver{txt: []string{token}, cname: target}, Now: func() time.Time { return now }}
	got, _ := c.CheckOne(context.Background(), domain(customdomain.StatusPending, time.Hour))
	if got != customdomain.StatusPending {
		t.Fatalf("status = %s, want pending", got)
	}
}

func TestCustomPendingTimeout(t *testing.T) {
	s := &fakeStore{}
	c := newChecker(&fakeResolver{txtErr: notFound}, &fakeCerts{}, s)
	c.PendingTimeout = time.Hour
	got, _ := c.CheckOne(context.Background(), domain(customdomain.StatusPending, 2*time.Hour))
	if got != customdomain.StatusFailed {
		t.Fatalf("status = %s, want failed", got)
	}
}

func TestRunOnce(t *testing.T) {
	r := &fakeResolver{txt: []string{token}, cname: target}
	c := &fakeCerts{status: customdomain.CertStatus{Issued: true}}
	pending := domain(customdomain.StatusPending, time.Hour)
	pending.ID = 1
	verified := domain(customdomain.StatusVerified, time.Hour)
	verified.ID = 2
	active := domain(customdomain.StatusActive, time.Hour)
	active.ID = 3
	s := &fakeStore{due: []customdomain.Domain{pending, verified, active}}
	res, err := newChecker(r, c, s).RunOnce(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if s.limit != 10 {
		t.Errorf("limit = %d, want 10", s.limit)
	}
	want := Result{Checked: 3, Verified: 1, Activated: 1}
	if res != want {
		t.Errorf("result = %+v, want %+v", res, want)
	}
}

func TestRunOnceKeepsGoingAndReturnsFirstError(t *testing.T) {
	r := &fakeResolver{txt: []string{token}, cname: target}
	c := &fakeCerts{addErr: errors.New("fly 500"), statusErr: errors.New("fly 503")}
	p := domain(customdomain.StatusPending, time.Hour)
	v := domain(customdomain.StatusVerified, time.Hour)
	v.ID = 8
	s := &fakeStore{due: []customdomain.Domain{p, v}}
	res, err := newChecker(r, c, s).RunOnce(context.Background(), 0)
	if err == nil || !strings.Contains(err.Error(), "fly 500") {
		t.Fatalf("err = %v, want the first (add) error", err)
	}
	// The pending domain is claimed, then returned to pending (2 calls);
	// the verified one records its status error (1 call).
	if res.Checked != 2 || res.Errors != 2 || len(s.sets) != 3 {
		t.Errorf("result = %+v sets=%d", res, len(s.sets))
	}
	if s.limit != DefaultMaxPerRun {
		t.Errorf("limit = %d, want default %d", s.limit, DefaultMaxPerRun)
	}
}

func TestRunOnceCountsRemovedAndFailed(t *testing.T) {
	r := &fakeResolver{txtErr: notFound}
	a := domain(customdomain.StatusActive, time.Hour)
	p := domain(customdomain.StatusPending, 80*time.Hour)
	p.ID = 9
	s := &fakeStore{due: []customdomain.Domain{a, p}}
	res, err := newChecker(r, &fakeCerts{}, s).RunOnce(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 1 || res.Failed != 1 {
		t.Errorf("result = %+v", res)
	}
}

func TestRunOnceDueError(t *testing.T) {
	s := &fakeStore{dueErr: errors.New("db down")}
	if _, err := newChecker(&fakeResolver{}, &fakeCerts{}, s).RunOnce(context.Background(), 1); err == nil {
		t.Fatal("want error")
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	s := &fakeStore{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		newChecker(&fakeResolver{}, &fakeCerts{}, s).Run(ctx, time.Millisecond)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limit != DefaultMaxPerRun {
		t.Errorf("Run never called RunOnce (limit=%d)", s.limit)
	}
}

func TestNewToken(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewToken()
	if len(a) != 32 || strings.Trim(a, "0123456789abcdef") != "" {
		t.Errorf("token %q is not 32 lowercase hex chars", a)
	}
	if a == b {
		t.Error("tokens repeat")
	}
}

// #1069: the first workspace to prove a hostname holds it; a later prover
// fails without a certificate being requested.
func TestCheckOneHostnameProvenByAnotherShop(t *testing.T) {
	s := &fakeStore{takenOn: customdomain.StatusVerified}
	c := &fakeCerts{}
	r := &fakeResolver{txt: []string{token}, cname: target}
	got, err := newChecker(r, c, s).CheckOne(context.Background(), domain(customdomain.StatusPending, time.Hour))
	if err != nil || got != customdomain.StatusFailed {
		t.Fatalf("got %s, %v; want failed", got, err)
	}
	if len(c.added) != 0 {
		t.Errorf("certificate requested for a hostname another shop holds")
	}
	if last := s.sets[len(s.sets)-1]; last.status != customdomain.StatusFailed || last.msg != MsgTakenByOther {
		t.Errorf("last SetStatus = %+v", last)
	}
}

// #1069: a lapsed plan disconnects the domain and deletes any certificate.
func TestCheckOnePlanEnded(t *testing.T) {
	for _, tc := range []struct {
		status  customdomain.Status
		certID  string
		deleted int
	}{
		{customdomain.StatusPending, "", 0},
		{customdomain.StatusPending, "cert-old", 0}, // never holds the hostname
		{customdomain.StatusVerified, "cert-1", 1},
		{customdomain.StatusActive, "cert-1", 1},
	} {
		s, c := &fakeStore{}, &fakeCerts{}
		ch := newChecker(&fakeResolver{txt: []string{token}, cname: target}, c, s)
		var asked int
		ch.Entitled = func(_ context.Context, ws int) (bool, error) { asked = ws; return false, nil }
		d := domain(tc.status, time.Hour)
		d.FlyCertID = tc.certID
		got, err := ch.CheckOne(context.Background(), d)
		if err != nil || got != customdomain.StatusRemoved {
			t.Fatalf("%s: got %s, %v; want removed", tc.status, got, err)
		}
		if asked != d.WorkspaceID {
			t.Errorf("%s: plan checked for workspace %d, want %d", tc.status, asked, d.WorkspaceID)
		}
		if len(s.sets) != 1 || s.sets[0].msg != MsgPlanEnded {
			t.Errorf("%s: sets = %+v", tc.status, s.sets)
		}
		if len(c.deleted) != tc.deleted || len(c.added) != 0 {
			t.Errorf("%s: deleted %d added %d, want %d/0", tc.status, len(c.deleted), len(c.added), tc.deleted)
		}
	}
}

// A plan that can't be read changes nothing (fail safe, retried later).
func TestCheckOnePlanUnknown(t *testing.T) {
	s, c := &fakeStore{}, &fakeCerts{}
	ch := newChecker(&fakeResolver{txt: []string{token}, cname: target}, c, s)
	ch.Entitled = func(context.Context, int) (bool, error) { return false, errors.New("db down") }
	got, err := ch.CheckOne(context.Background(), domain(customdomain.StatusActive, time.Hour))
	if err == nil || got != customdomain.StatusActive || len(s.sets) != 0 || len(c.deleted) != 0 {
		t.Fatalf("got %s, %v, sets=%d deleted=%d", got, err, len(s.sets), len(c.deleted))
	}
}

// An entitled workspace is checked as usual.
func TestCheckOnePlanIncluded(t *testing.T) {
	s, c := &fakeStore{}, &fakeCerts{status: customdomain.CertStatus{Issued: true}}
	ch := newChecker(&fakeResolver{txt: []string{token}, cname: target}, c, s)
	ch.Entitled = func(context.Context, int) (bool, error) { return true, nil }
	got, err := ch.CheckOne(context.Background(), domain(customdomain.StatusVerified, time.Hour))
	if err != nil || got != customdomain.StatusActive {
		t.Fatalf("got %s, %v; want active", got, err)
	}
}

// #1058 should-fix: a certificate that never issues times out and is deleted.
func TestCheckOneVerifiedTimesOut(t *testing.T) {
	s, c := &fakeStore{}, &fakeCerts{status: customdomain.CertStatus{Detail: "stuck"}}
	d := domain(customdomain.StatusVerified, 73*time.Hour)
	got, err := newChecker(&fakeResolver{}, c, s).CheckOne(context.Background(), d)
	if err != nil || got != customdomain.StatusFailed {
		t.Fatalf("got %s, %v; want failed", got, err)
	}
	if len(c.deleted) != 1 || s.sets[len(s.sets)-1].msg != MsgCertTimedOut {
		t.Errorf("deleted=%d sets=%+v", len(c.deleted), s.sets)
	}
}
