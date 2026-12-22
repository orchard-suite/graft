package web

import (
	"net/http"
)

// The events port is where the Vantage hub calls Graft (GRF-5010). It
// trusts one thing: a sender's bearer token. The hub asks here whether
// Graft holds a person's grant (GRF-5013), and opens and ends each live
// session (ORC-0063).

// eventRoutes are the events port's routes, for the hub.
func (s *Server) eventRoutes() []route {
	return append([]route{
		{"GET /v1/people/{person}/pass", s.personPass},
	}, s.liveRoutes()...)
}

// Events builds the events port. protect must leave the sender's name on
// every request it lets through.
func (s *Server) Events(protect func(http.Handler) http.Handler) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.eventRoutes() {
		mux.Handle(rt.pattern, protect(rt.handler))
	}
	mux.Handle("/", protect(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "no such API route")
	})))
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	return s.logged(mux)
}
