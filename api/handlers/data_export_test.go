package handlers

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/alerts"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/repository"
)

// exportFunc is a WorkspaceData whose export is a function.
type exportFunc func(ctx context.Context, sink export.Sink) error

func (f exportFunc) Export(ctx context.Context, _ int, _ export.Access, sink export.Sink) error {
	return f(ctx, sink)
}
func (exportFunc) Delete(context.Context, int, string) error           { return nil }
func (exportFunc) SetTimeZone(context.Context, int, int, string) error { return nil }
func (exportFunc) SetCountry(context.Context, int, int, string) error  { return nil }
func (exportFunc) CurrencyState(context.Context, int) (repository.CurrencyState, error) {
	return repository.CurrencyState{}, nil
}
func (exportFunc) RepriceItems(context.Context, int) ([]repository.RepriceItem, string, error) {
	return nil, "", nil
}
func (exportFunc) Reprice(context.Context, int, int, repository.RepriceInput) error { return nil }

const exportTestWriteTimeout = 300 * time.Millisecond

// exportServer serves /data behind the production wrappers, with a short
// WriteTimeout, signed in as the owner.
func exportServer(t *testing.T, data WorkspaceData) *httptest.Server {
	t.Helper()
	h := NewDataHandler(nil, data, nil)
	acct := domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7, Name: "Rivera Coffee"}}
	signedIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(WithAccount(r.Context(), acct)))
	})
	srv := httptest.NewUnstartedServer(httpsec.RequestID(httpsec.AccessLog(alerts.Middleware(nil, httpsec.BodyLimit(signedIn)))))
	srv.Config.WriteTimeout = exportTestWriteTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// lockedBuffer collects the log while the server is still writing to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// sendNoise adds n rows that don't compress, so the bytes reach the client.
func sendNoise(sink export.Sink, n int) error {
	for i := range n {
		if err := sink.Row([]string{fmt.Sprint(i), fmt.Sprintf("%x%x%x%x", rand.Uint64(), rand.Uint64(), rand.Uint64(), rand.Uint64())}); err != nil {
			return err
		}
	}
	return nil
}

// An export that takes longer than the server's WriteTimeout still arrives
// whole.
func TestExportOutlastsWriteTimeout(t *testing.T) {
	srv := exportServer(t, exportFunc(func(_ context.Context, sink export.Sink) error {
		for _, name := range []string{"orders", "audit_history", "stock_movements"} {
			if err := sink.File(name, []string{"id", "note"}); err != nil {
				return err
			}
			time.Sleep(exportTestWriteTimeout)
			if err := sendNoise(sink, 2000); err != nil {
				return err
			}
		}
		return nil
	}))
	resp, err := http.Get(srv.URL + "/data/export.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("download cut off after %d bytes: %v", len(body), err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="aumkeeper-rivera-coffee-`) ||
		resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc) // checks each file's checksum
		rc.Close()
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		if f.Name != "README.txt" && bytes.Count(content, []byte("\n")) != 2001 {
			t.Errorf("%s has %d lines", f.Name, bytes.Count(content, []byte("\n")))
		}
	}
	if len(zr.File) != 4 {
		t.Errorf("%d files, want 4", len(zr.File))
	}
}

// Once the ZIP has started an error can't become an error page. The
// download must fail in the client, what arrived must not open as a ZIP,
// and the log must say so.
func TestExportFailurePartwayIsNotAZip(t *testing.T) {
	var logged lockedBuffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	srv := exportServer(t, exportFunc(func(_ context.Context, sink export.Sink) error {
		if err := sink.File("orders", []string{"id", "note"}); err != nil {
			return err
		}
		if err := sendNoise(sink, 5000); err != nil {
			return err
		}
		return errors.New("database went away")
	}))
	resp, err := http.Get(srv.URL + "/data/export.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Error("a failed export must not end like a finished download")
	}
	if len(body) == 0 {
		t.Error("the test must fail after bytes were sent")
	}
	if _, err := zip.NewReader(bytes.NewReader(body), int64(len(body))); err == nil {
		t.Error("a failed export opens as a complete ZIP")
	}
	srv.Close() // waits for the handler, so its log line is written
	if s := logged.String(); !strings.Contains(s, "workspace 7 stopped partway") || !strings.Contains(s, "database went away") {
		t.Errorf("the failure isn't logged: %q", s)
	}
}

// Before the first byte there is still time for a proper answer.
func TestExportFailureBeforeStartIsAnErrorPage(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"database error":  {errors.New("no connection"), http.StatusInternalServerError},
		"already running": {repository.ErrExportRunning, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			srv := exportServer(t, exportFunc(func(context.Context, export.Sink) error {
				time.Sleep(exportTestWriteTimeout + 100*time.Millisecond)
				return tc.err
			}))
			resp, err := http.Get(srv.URL + "/data/export.zip")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.want || resp.Header.Get("Content-Disposition") != "" || !strings.Contains(string(body), "again") {
				t.Errorf("%d %v %q", resp.StatusCode, resp.Header, body)
			}
		})
	}
}

// Each export holds a database connection, so only a few run at once on a
// machine; a finished or failed one frees its place.
func TestExportsAtOnceAreLimited(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv := exportServer(t, exportFunc(func(context.Context, export.Sink) error {
		started <- struct{}{}
		<-release
		return errors.New("stopped")
	}))
	codes := make(chan int, maxExports)
	get := func() int {
		resp, err := http.Get(srv.URL + "/data/export.zip")
		if err != nil {
			t.Error(err)
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for range maxExports {
		go func() { codes <- get() }()
		<-started
	}
	if code := get(); code != http.StatusTooManyRequests {
		t.Errorf("one export too many: %d", code)
	}
	close(release)
	for range maxExports {
		<-codes
	}
	go func() { codes <- get() }()
	select {
	case <-started:
		<-codes
	case <-time.After(5 * time.Second):
		t.Fatal("a finished export didn't free its place")
	}
}
