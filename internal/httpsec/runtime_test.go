package httpsec

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestBodyLimit(t *testing.T) {
	var read int
	var readErr error
	h := BodyLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		read, readErr = int(n), err
	}))
	send := func(ct string, size int, declare bool) int {
		req := httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader(make([]byte, size)))
		req.Header.Set("Content-Type", ct)
		if !declare {
			req.ContentLength = -1 // chunked: size unknown up front
		}
		rec := httptest.NewRecorder()
		read, readErr = 0, nil
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := send("application/x-www-form-urlencoded", MaxFormBody, true); code != 200 || readErr != nil || read != MaxFormBody {
		t.Errorf("form at the limit: %d %v", code, readErr)
	}
	if code := send("application/x-www-form-urlencoded", MaxFormBody+1, true); code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared oversize form: %d", code)
	}
	send("application/x-www-form-urlencoded", MaxFormBody+10, false)
	if readErr == nil || read > MaxFormBody {
		t.Errorf("chunked oversize form read %d bytes, err %v", read, readErr)
	}
	if code := send("multipart/form-data; boundary=x", 5<<20, true); code != 200 || readErr != nil {
		t.Errorf("5 MB upload: %d %v", code, readErr)
	}
	if code := send("multipart/form-data; boundary=x", MaxMultipartBody+1, true); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize upload: %d", code)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != 200 {
		t.Errorf("GET without body: %d", rec.Code)
	}
}

func TestRequestID(t *testing.T) {
	var got string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = RequestIDFrom(r.Context()) }))
	run := func(hdr map[string]string) (string, string) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return got, rec.Header().Get("X-Request-Id")
	}
	if ctx, hdr := run(map[string]string{"Fly-Request-Id": "01HXYZ-abc_9"}); ctx != "01HXYZ-abc_9" || hdr != ctx {
		t.Errorf("Fly ID: %q %q", ctx, hdr)
	}
	if ctx, _ := run(map[string]string{"X-Request-Id": "client-42"}); ctx != "client-42" {
		t.Errorf("incoming X-Request-Id: %q", ctx)
	}
	a, _ := run(map[string]string{"X-Request-Id": "evil\nid=forged"})
	b, _ := run(nil)
	if len(a) != 16 || len(b) != 16 || a == b || strings.Contains(a, "\n") {
		t.Errorf("generated IDs: %q %q", a, b)
	}
	if run2, _ := run(map[string]string{"X-Request-Id": strings.Repeat("a", 65)}); len(run2) != 16 {
		t.Error("over-long incoming IDs are replaced")
	}
	if RequestIDFrom(httptest.NewRequest(http.MethodGet, "/", nil).Context()) != "" {
		t.Error("no ID outside the middleware")
	}
}

func TestAccessLog(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	h := RequestID(AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte("hello"))
	})))
	for _, p := range []string{"/orders?token=secret", "/missing", "/static/app.css", "/healthz"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Fly-Request-Id", "req1")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	out := buf.String()
	if !strings.Contains(out, "GET /orders 200 5B ") || !strings.Contains(out, "id=req1") || !strings.Contains(out, "GET /missing 404") {
		t.Errorf("log:\n%s", out)
	}
	if strings.Contains(out, "secret") || strings.Contains(out, "/static/") || strings.Contains(out, "/healthz") {
		t.Errorf("log must skip query strings, static files and health checks:\n%s", out)
	}
}

// A slow upload gets longer than the server's WriteTimeout to arrive.
func TestBodyLimitExtendsUploadDeadline(t *testing.T) {
	h := BodyLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Write([]byte("ok"))
	}))
	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	send := func(ct string) (int, error) {
		pr, pw := io.Pipe()
		go func() {
			for i := 0; i < 6; i++ {
				time.Sleep(100 * time.Millisecond) // 600ms total: past WriteTimeout
				pw.Write(make([]byte, 1024))
			}
			pw.Close()
		}()
		req, _ := http.NewRequest(http.MethodPost, srv.URL, pr)
		req.Header.Set("Content-Type", ct)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if string(b) != "ok" {
			return resp.StatusCode, io.ErrUnexpectedEOF
		}
		return resp.StatusCode, nil
	}
	if code, err := send("multipart/form-data; boundary=x"); err != nil || code != 200 {
		t.Fatalf("slow upload: %d %v", code, err)
	}
	if _, err := send("application/x-www-form-urlencoded"); err == nil {
		t.Fatal("a slow ordinary form should still hit the server timeout")
	}
}
