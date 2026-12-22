package web

import (
	"context"
	"net/http"
	"time"
)

// Ready says whether this copy of Graft may take traffic: nil once it is.
type Ready func(ctx context.Context) error

// WithReady sets what readyz asks. Unset, a copy is ready once it serves.
func (s *Server) WithReady(r Ready) { s.ready = r }

// readyz answers 200 while this copy may take traffic, and 503 with why
// while it starts, stops, or cannot reach its database, so a rolling
// release sends nothing to a copy that cannot answer it.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.ready != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.ready(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	_, _ = w.Write([]byte("ok"))
}
