package serve

import (
	"net/http"
	"sync"

	"github.com/smagew/whydiff/internal/review"
)

// writeJSON is serve.mjs's json(res, code, obj): JSON.stringify(obj) with the JSON content type.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	w.Write([]byte(review.Stringify(v, 0)))
}

// stream is a newline-delimited JSON response. NDJSON rather than SSE: the request is a POST
// (the anchor does not fit in a query string), and fetch's ReadableStream reads this directly.
// Flushed per event so the page shows progress as it happens. Writes after end (a timed-out
// CLI still flushing events) are dropped, as res.write on an ended response was swallowed.
type stream struct {
	mu    sync.Mutex
	w     http.ResponseWriter
	ended bool
}

func startStream(w http.ResponseWriter) *stream {
	h := w.Header()
	h.Set("content-type", "application/x-ndjson; charset=utf-8")
	h.Set("cache-control", "no-cache")
	h.Set("x-accel-buffering", "no")
	w.WriteHeader(200)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	return &stream{w: w}
}

func (s *stream) emit(o any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.w.Write([]byte(review.Stringify(o, 0) + "\n"))
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *stream) end() {
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
}
