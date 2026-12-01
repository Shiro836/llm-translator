package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// ETagMiddleware buffers GET responses, computes an ETag from the body hash,
// and returns 304 Not Modified when the client's If-None-Match matches.
func ETagMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Accept") == "text/event-stream" {
			next.ServeHTTP(w, r)
			return
		}

		rec := &etagRecorder{
			ResponseWriter: w,
			status:         http.StatusOK,
		}
		next.ServeHTTP(rec, r)

		// Only ETag successful HTML responses.
		if rec.status < 200 || rec.status >= 300 {
			w.WriteHeader(rec.status)
			w.Write(rec.body)
			return
		}

		hash := sha256.Sum256(rec.body)
		etag := `"` + hex.EncodeToString(hash[:8]) + `"`

		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}

		w.Header().Set("ETag", etag)
		w.WriteHeader(rec.status)
		w.Write(rec.body)
	})
}

type etagRecorder struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (r *etagRecorder) WriteHeader(code int) {
	r.status = code
}

func (r *etagRecorder) Write(b []byte) (int, error) {
	r.body = append(r.body, b...)
	return len(b), nil
}
