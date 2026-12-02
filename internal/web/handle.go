package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/platformkit/v3/door"
)

// Handle builds the handle port: what the agent's own `graft` CLI and its
// engine call from inside the sandbox. It trusts one thing, the secret of
// an agent session that runs now, which names that request and nothing
// else. It is the gate: every tool call and model call leaves a sandbox
// through it, and it adds each one's authority after (GRF-2009).
func (s *Server) Handle() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tools", s.handled(s.handleTools))
	mux.HandleFunc("POST /tools/{id}/call", s.handled(s.handleCall))
	mux.HandleFunc("POST /evidence", s.handled(s.handleEvidence))
	// The model's door: an agent session's engine calls the model here,
	// and the gate adds the credential (GRF-2009).
	mux.Handle("/model/", s.modelDoor())
	mux.HandleFunc("GET /healthz", healthz)
	return s.logged(mux)
}

// handled finds the request a handle secret serves before the handler runs.
func (s *Server) handled(next func(http.ResponseWriter, *http.Request, *store.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		req, err := s.desk.ByHandle(r.Context(), secret)
		if errors.Is(err, desk.ErrNoHandle) {
			s.log.WarnContext(r.Context(), "handle refused", "route", r.Pattern)
			writeError(w, http.StatusUnauthorized, "no request is being worked under this handle")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		next(w, r, req)
	}
}

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request, req *store.Request) {
	list, err := s.desk.Tools(r.Context(), req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCall(w http.ResponseWriter, r *http.Request, req *store.Request) {
	var in struct {
		Env    string         `json:"env"`
		Inputs map[string]any `json:"inputs"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	res, err := s.desk.CallTool(r.Context(), req, r.PathValue("id"), in.Env, in.Inputs)
	if errors.Is(err, desk.ErrNoTool) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "tool call failed", "request", req.ID, "tool", r.PathValue("id"), "error", err)
		writeError(w, http.StatusBadGateway, "the tool could not be called")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEvidence(w http.ResponseWriter, r *http.Request, req *store.Request) {
	var in struct {
		Ref  string `json:"ref"`
		Note string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	n, err := s.desk.AddEvidence(r.Context(), req, in.Ref, in.Note)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]int{"evidence": n})
}

// consent sends a person to the sign-in provider to let a template act for
// them, once (GRF-2009).
func (s *Server) consent(w http.ResponseWriter, r *http.Request) {
	person := door.From(r.Context()).Email
	u, err := s.desk.ConsentURL(r.Context(), person, r.PathValue("template"))
	switch {
	case errors.Is(err, desk.ErrNoTool):
		writeError(w, http.StatusNotFound, "no such template acts for a person")
		return
	case errors.Is(err, desk.ErrNoSignIn):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, u, http.StatusFound)
}

// consentCallback takes the sign-in provider's answer to a consent.
func (s *Server) consentCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		s.log.InfoContext(r.Context(), "consent not given", "error", e)
		writeText(w, http.StatusOK, "You did not consent, so nothing acts for you. Go back to the item when you want to.")
		return
	}
	person := door.From(r.Context()).Email
	template, err := s.desk.Consented(r.Context(), person, q.Get("state"), q.Get("code"))
	switch {
	case errors.Is(err, desk.ErrConsentRefused):
		writeText(w, http.StatusForbidden, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	writeText(w, http.StatusOK, "Done. "+template+" may now act for you on what it asked for, and nothing more. Its runs that waited for you go on by themselves. You can close this page; you take it back at your sign-in provider.")
}

func writeText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n"))
}
