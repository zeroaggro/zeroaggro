// Package pushtest is a fake HTTP service for the tests of HTTP sink
// kinds: an httptest TLS server that records every request and answers
// with scripted replies.
package pushtest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Request is one request the server got.
type Request struct {
	Method string
	// Path is the escaped path, e.g. "/topic/za…".
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// Reply is a scripted answer.
type Reply struct {
	Status int // 0 = 200
	Header map[string]string
	Body   string
	// Echo, if set, makes the body from the request body (a service that
	// answers with what was posted, like Gotify and ntfy).
	Echo func(body []byte) string
}

// Server is the fake service.
type Server struct {
	*httptest.Server
	mu      sync.Mutex
	reqs    []Request
	replies []Reply
	def     Reply
}

// New starts a server whose default answer is def; it is closed when t
// ends.
func New(t testing.TB, def Reply) *Server {
	t.Helper()
	s := &Server{def: def}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, Request{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: b})
	rep := s.def
	if len(s.replies) > 0 {
		rep, s.replies = s.replies[0], s.replies[1:]
	}
	s.mu.Unlock()
	for k, v := range rep.Header {
		w.Header().Set(k, v)
	}
	if rep.Status != 0 {
		w.WriteHeader(rep.Status)
	}
	if rep.Echo != nil {
		rep.Body = rep.Echo(b)
	}
	_, _ = io.WriteString(w, rep.Body)
}

// Queue appends replies used, in order, for the next requests; then the
// default applies again.
func (s *Server) Queue(r ...Reply) {
	s.mu.Lock()
	s.replies = append(s.replies, r...)
	s.mu.Unlock()
}

// Requests returns the requests so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Reset forgets the recorded requests and queued replies.
func (s *Server) Reset() {
	s.mu.Lock()
	s.reqs, s.replies = nil, nil
	s.mu.Unlock()
}
