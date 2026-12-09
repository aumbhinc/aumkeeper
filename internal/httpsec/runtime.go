package httpsec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"
)

// Request size limits (#190). Uploads (multipart) get the larger limit;
// the upload handlers then enforce their own, tighter caps.
const (
	MaxFormBody      = 1 << 20   // 1 MB: every ordinary form and JSON post
	MaxMultipartBody = 110 << 20 // 110 MB: the largest upload (task videos)

	// UploadDeadline is how long an upload may take to arrive and be
	// answered. The server's WriteTimeout (10s) counts from the end of the
	// request headers, so without this a video sent over a phone
	// connection would be cut off partway.
	UploadDeadline = 10 * time.Minute
)

// BodyLimit stops oversized requests before handlers read them: bodies
// past the limit fail to read and handlers answer as for any bad form.
func BodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			limit := int64(MaxFormBody)
			if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil && mt == "multipart/form-data" {
				limit = MaxMultipartBody
				rc := http.NewResponseController(w)
				deadline := time.Now().Add(UploadDeadline)
				_ = rc.SetReadDeadline(deadline) // unsupported writers (tests) just keep the defaults
				_ = rc.SetWriteDeadline(deadline)
			}
			if r.ContentLength > limit {
				http.Error(w, "That upload is too large.", http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

type requestIDKey struct{}

// RequestID gives every request an ID, so one customer's problem can be
// found in the logs and in alert emails. It reuses Fly's Fly-Request-Id
// (or an incoming X-Request-Id) when it looks sane, and returns the ID in
// the X-Request-Id response header.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := cleanID(r.Header.Get("Fly-Request-Id"))
		if id == "" {
			id = cleanID(r.Header.Get("X-Request-Id"))
		}
		if id == "" {
			id = newID()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

// RequestIDFrom returns the request's ID, or "".
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// cleanID keeps an incoming ID only if it is short and plain (letters,
// digits, - and _), so it can't forge log lines.
func cleanID(s string) string {
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return ""
		}
	}
	return s
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b[:])
}

// AccessLog writes one line per request: method, path, status, size,
// time taken and request ID. Static files and health checks are left out
// to keep the log readable. Query strings are never logged (they can
// carry sign-in tokens).
func AccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		sw := &countingWriter{ResponseWriter: w}
		defer func() {
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			log.Printf("%s %s %d %dB %s id=%s", r.Method, r.URL.Path, status, sw.bytes,
				time.Since(start).Round(time.Millisecond), RequestIDFrom(r.Context()))
		}()
		next.ServeHTTP(sw, r)
	})
}

func quietPath(p string) bool {
	return strings.HasPrefix(p, "/static/") || p == "/healthz" || p == "/readyz" || p == "/favicon.ico"
}

type countingWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *countingWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *countingWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

// Unwrap lets http.ResponseController reach Flush and deadlines.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
